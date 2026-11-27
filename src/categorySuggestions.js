// Keep the report contract separate from the page, so malformed imports never reach move actions.
const identityKeys = ['device', 'inode', 'size', 'mtime_ns', 'ctime_ns'];
const text = value => typeof value === 'string' && value.length > 0 && !value.includes('\0');
const positiveID = value => Number.isSafeInteger(value) && value > 0;
export function validCategoryName(value) {
  return typeof value === 'string' && value.trim().length > 0 && value.trim().length <= 100 &&
    !/[\\/\0]/.test(value) && !['.', '..', '.video-library-trash'].includes(value.trim().toLowerCase());
}
export function parseSuggestionReport(raw) {
  const report = typeof raw === 'string' ? JSON.parse(raw) : raw;
  const fail = () => { throw new Error('Invalid or unsupported category-suggestion report.'); };
  if (!report || report.version !== 1 || !text(report.root) || !report.root.startsWith('/') ||
      !report.models || !['vision', 'embedding'].every(kind => text(report.models[kind]?.name) && text(report.models[kind]?.digest)) ||
      !report.settings || !Number.isInteger(report.settings.frames) || report.settings.frames < 1 || report.settings.frames > 8 ||
      !Number.isFinite(report.settings.similarity) || report.settings.similarity <= 0 || report.settings.similarity >= 1 ||
      !Number.isInteger(report.settings.min_group_size) || report.settings.min_group_size < 2 || !text(report.settings.prompt_version) ||
      !Array.isArray(report.groups) || !Array.isArray(report.ungrouped) || !Array.isArray(report.errors) ||
      report.groups.length > 50000) fail();
  const ids = new Set(), paths = new Set(), groupIDs = new Set();
  let count = 0;
  function validateItem(item, grouped) {
    const source = item?.snapshot;
    if (!source || !positiveID(source.id) || !text(source.path) || !text(source.category) ||
        source.root !== report.root || !source.path.startsWith(report.root.replace(/\/$/, '') + '/') ||
        source.path.split('/').includes('..') || !Number.isSafeInteger(source.size_bytes) || source.size_bytes < 0 ||
        !Number.isFinite(source.mtime) || !source.identity ||
        identityKeys.some(key => typeof source.identity[key] !== 'string' || !/^-?\d+$/.test(source.identity[key])) ||
        source.identity.size !== String(source.size_bytes) ||
        typeof item.description !== 'string' || item.description.length > 6004 ||
        (grouped && (!Number.isFinite(item.similarity) || item.similarity < -1 || item.similarity > 1)) ||
        ids.has(source.id) || paths.has(source.path) || ++count > 100000) fail();
    ids.add(source.id); paths.add(source.path);
    // Only pass the documented fields to the strict backend decoder.
    return { description: item.description, similarity: item.similarity,
      snapshot: { id: source.id, root: source.root, path: source.path, category: source.category,
        size_bytes: source.size_bytes, mtime: source.mtime,
        identity: Object.fromEntries(identityKeys.map(key => [key, source.identity[key]])) } };
  }
  const groups = report.groups.map(group => {
    if (!group || !/^group-[1-9]\d*$/.test(group.id) || groupIDs.has(group.id) || !validCategoryName(group.suggested_name) ||
        !Array.isArray(group.items) || !group.items.length || !Array.isArray(group.representative_ids) ||
        !group.representative_ids.length || group.representative_ids.length > 5) fail();
    groupIDs.add(group.id);
    const items = group.items.map(item => validateItem(item, true));
    if (new Set(group.representative_ids).size !== group.representative_ids.length ||
        group.representative_ids.some(id => !items.some(item => item.snapshot.id === id))) fail();
    return { id: group.id, suggested_name: group.suggested_name, representative_ids: group.representative_ids, items };
  });
  report.ungrouped.forEach(item => validateItem(item, false));
  return { root: report.root, groups, ungroupedCount: report.ungrouped.length, errorCount: report.errors.length };
}

export function currentSuggestionMedia(entry, videosByID) {
  const item = videosByID.get(entry.snapshot.id), source = entry.snapshot;
  if (!item || item.missing || item.root !== source.root || item.path !== source.path ||
      item.category !== source.category || item.size_bytes !== source.size_bytes || item.mtime !== source.mtime) return null;
  return item;
}
