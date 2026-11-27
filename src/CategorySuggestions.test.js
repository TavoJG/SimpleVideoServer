import { describe, it, expect, vi } from 'vitest';
import { mount, flushPromises } from '@vue/test-utils';
import CategorySuggestions from './CategorySuggestions.vue';
import { parseSuggestionReport } from './categorySuggestions';

function fixture(count = 3) {
  const videos = Array.from({ length: count }, (_, i) => ({ id: i + 1, root: '/library', path: `/library/${i + 1}.jpg`,
    relative_path: `${i + 1}.jpg`, category: 'Uncategorized', size_bytes: 42, mtime: 1,
    media_type: i === 1 ? 'video' : 'image', title: `Item ${i + 1}`, stream_url: `/media/${i + 1}`, thumbnail_url: `/thumb/${i + 1}` }));
  const items = videos.map(video => ({ snapshot: { id: video.id, root: video.root, path: video.path, category: video.category,
    size_bytes: video.size_bytes, mtime: video.mtime, identity: { device: '1', inode: String(video.id), size: '42', mtime_ns: '1000000000', ctime_ns: '1000000000' } },
    description: 'A beach outdoors', similarity: .9 }));
  return { videos, report: { version: 1, root: '/library',
    models: { vision: { name: 'vision', digest: 'v1' }, embedding: { name: 'embedding', digest: 'e1' } },
    settings: { frames: 5, similarity: .65, min_group_size: 3, prompt_version: 'category-discovery-v1' },
    groups: [{ id: 'group-1', suggested_name: 'Beaches', representative_ids: [1], items }], ungrouped: [], errors: [] } };
}
async function setup(count = 3, api = vi.fn()) {
  const { videos, report } = fixture(count);
  const wrapper = mount(CategorySuggestions, { props: { videos, categories: [{ name: 'Uncategorized' }, { name: 'Private', locked: true, unlocked: false }], api } });
  await wrapper.vm.importFile({ target: { files: [{ size: 100, text: async () => JSON.stringify(report) }] } });
  return { wrapper, videos, report, api };
}
describe('category suggestion reports', () => {
  it('validates version, malformed snapshots and overlapping memberships before use', () => {
    const { report } = fixture();
    expect(parseSuggestionReport(report).groups).toHaveLength(1);
    expect(() => parseSuggestionReport({ ...report, version: 2 })).toThrow();
    const duplicated = structuredClone(report);
    duplicated.groups.push({ ...duplicated.groups[0], id: 'group-2' });
    expect(() => parseSuggestionReport(duplicated)).toThrow();
    const invalid = structuredClone(report);
    invalid.groups[0].items[0].snapshot.identity.inode = 123;
    expect(() => parseSuggestionReport(invalid)).toThrow();
    const crossroot = structuredClone(report);
    crossroot.groups[0].items[0].snapshot.root = '/other';
    expect(() => parseSuggestionReport(crossroot)).toThrow();
    expect(() => parseSuggestionReport('{')).toThrow();
  });
});
describe('category suggestion review', () => {
  it('shows mixed previews, paginates and initially selects all valid items', async () => {
    const { wrapper, api } = await setup(13);
    expect(wrapper.findAll('.suggestion-media')).toHaveLength(12);
    expect(wrapper.findAll('video')).toHaveLength(1);
    expect(wrapper.vm.chosen).toHaveLength(13);
    wrapper.vm.page = 1; await wrapper.vm.$nextTick();
    expect(wrapper.findAll('.suggestion-media')).toHaveLength(1);
    wrapper.vm.state.selected = [13];
    expect(wrapper.vm.chosen).toHaveLength(1);
    wrapper.vm.query = 'not-a-group'; await wrapper.vm.$nextTick();
    expect(wrapper.findAll('.suggestion-group')).toHaveLength(0);
    expect(api).not.toHaveBeenCalled();
    wrapper.unmount();
  });
  it('excludes inaccessible, missing and stale sources and rejects locked destinations', async () => {
    const { wrapper, videos } = await setup();
    await wrapper.setProps({ videos: [videos[0], { ...videos[1], missing: true }, { ...videos[2], path: '/moved.jpg' }] });
    expect(wrapper.vm.activeItems).toHaveLength(1);
    wrapper.vm.state.name = 'Private';
    expect(wrapper.vm.validDestination).toBe(false);
    wrapper.vm.state.name = '../escape';
    expect(wrapper.vm.validDestination).toBe(false);
    await wrapper.setProps({ categories: [{ name: 'Uncategorized', locked: true, unlocked: false }] });
    expect(wrapper.vm.activeItems).toHaveLength(0);
    expect(wrapper.findAll('.suggestion-media')).toHaveLength(0);
    wrapper.unmount();
  });
  it('moves only the chosen sources, preserves failed selections, and retries explicitly', async () => {
    const { videos } = fixture();
    const api = vi.fn().mockResolvedValueOnce({ results: [{ id: 1, success: true, video: { ...videos[0], category: 'Coast' } }, { id: 2, success: false, error: 'Media changed' }] })
      .mockResolvedValueOnce({ results: [{ id: 2, success: true, video: { ...videos[1], category: 'Coast' } }] });
    const { wrapper } = await setup(3, api);
    wrapper.vm.state.name = 'Coast'; wrapper.vm.state.selected = [1, 2];
    await wrapper.vm.applyGroup();
    const payload = JSON.parse(api.mock.calls[0][1].body);
    expect(api.mock.calls[0][0]).toBe('/api/category-suggestions/apply');
    expect(payload.category).toBe('Coast');
    expect(payload.items.map(item => item.id)).toEqual([1, 2]);
    expect(payload.items[0].identity.mtime_ns).toBe('1000000000');
    expect(wrapper.vm.state.selected).toEqual([2]);
    expect(wrapper.vm.failures[2]).toBe('Media changed');
    expect(wrapper.vm.activeGroup.items.map(item => item.snapshot.id)).toEqual([2, 3]);
    expect(wrapper.emitted('moved')).toHaveLength(1);
    await wrapper.vm.applyGroup();
    expect(wrapper.emitted('moved')).toHaveLength(2);
    expect(wrapper.vm.activeGroup.items.map(item => item.snapshot.id)).toEqual([3]);
    wrapper.unmount();
  });
  it('guards repeated clicks and keeps groups after network errors', async () => {
    let reject;
    const api = vi.fn(() => new Promise((_, no) => { reject = no; }));
    const { wrapper } = await setup(3, api);
    const first = wrapper.vm.applyGroup();
    await wrapper.vm.applyGroup();
    expect(api).toHaveBeenCalledTimes(1);
    reject(new Error('offline')); await first;
    expect(wrapper.vm.groups).toHaveLength(1);
    expect(wrapper.vm.chosen).toHaveLength(3);
    expect(wrapper.vm.message).toContain('offline');
    wrapper.unmount();
  });
  it('advances when an entire group is applied and supports skipping without moves', async () => {
    const { videos } = fixture();
    const { wrapper, report, api } = await setup(3, vi.fn().mockResolvedValue({ results: videos.map(video => ({ id: video.id, success: true, video })) }));
    wrapper.vm.skipGroup(); expect(wrapper.vm.state.skipped).toBe(true); expect(api).not.toHaveBeenCalled();
    await wrapper.vm.applyGroup();
    expect(wrapper.vm.groups).toHaveLength(0);
    expect(wrapper.text()).toContain('No suggested groups remain');
    await wrapper.vm.importFile({ target: { files: [{ size: 100, text: async () => JSON.stringify({ ...report, version: 999 }) }] } });
    await flushPromises();
    expect(wrapper.vm.loaded).toBe(false);
    expect(wrapper.vm.message).toContain('unsupported');
    wrapper.unmount();
  });
});
