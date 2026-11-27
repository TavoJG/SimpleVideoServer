<template>
  <section class="category-suggestions" aria-label="Category suggestions">
    <h1>Suggest categories</h1>
    <p>Import an analysis report, review a group, then move its selected files. Suggestions are based on descriptions of visible content, not certainty.</p>
    <label>Category-suggestion JSON report
      <input type="file" accept=".json,application/json" :disabled="busy" @change="importFile" />
    </label>
    <p role="status" class="suggestion-status">{{ message }}</p>
    <p v-if="loaded">{{ groups.length }} pending groups · {{ ungroupedCount }} ungrouped files · {{ errorCount }} analysis errors. Choices reset when you leave or reload this page.</p>
    <div v-if="groups.length" class="suggestion-layout">
      <nav class="suggestion-groups" aria-label="Suggested groups">
        <label>Search groups<input v-model="query" type="search" :disabled="busy" /></label>
        <button v-for="group in filteredGroups" :key="group.id" class="suggestion-group" :class="{ active: group.id === activeId }"
                :disabled="busy" :aria-current="group.id === activeId ? 'true' : undefined" @click="openGroup(group.id)">
          <span class="suggestion-thumbnails"><img v-for="media in representatives(group)" :key="media.id" :src="media.thumbnail_url || media.stream_url" alt="" loading="lazy" /></span>
          <strong>{{ states[group.id]?.name || group.suggested_name }}</strong>
          <span>{{ available(group).length }} available / {{ group.items.length }} pending</span>
          <span v-if="states[group.id]?.skipped">Skipped</span>
        </button>
        <p v-if="!filteredGroups.length">No groups match your search.</p>
      </nav>
      <section v-if="activeGroup && state" class="suggestion-detail" aria-label="Review suggested group">
        <h2>{{ activeGroup.suggested_name }}</h2>
        <p>{{ activeGroup.items.length - activeItems.length }} items unavailable or changed since analysis. Unlock categories in the library and reimport if needed.</p>
        <label>Destination category<input v-model="state.name" list="suggestion-destinations" maxlength="100" :disabled="busy" /></label>
        <datalist id="suggestion-destinations"><option v-for="name in destinations" :key="name" :value="name" /></datalist>
        <div class="suggestion-actions">
          <button class="save-button" :disabled="busy || !chosen.length || !validDestination" @click="applyGroup">
            {{ busy ? 'Moving…' : 'Move selected files to category' }}
          </button>
          <span>{{ chosen.length }} selected → {{ state.name || '(choose category)' }}</span>
          <button :disabled="busy" @click="skipGroup">Skip group</button>
        </div>
        <p v-if="!validDestination" role="alert">Choose a single folder name of up to 100 characters and an unlocked destination.</p>
        <p>Files will move on disk. Existing titles, favorites, and other metadata are preserved.</p>
        <div class="suggestion-actions">
          <button :disabled="busy" @click="state.selected = activeItems.map(entry => entry.snapshot.id)">Select all available</button>
          <button :disabled="busy" @click="state.selected = []">Clear selection</button>
          <button :disabled="busy || page === 0" @click="page--">Previous page</button>
          <span>Page {{ page + 1 }} of {{ pageCount }}</span>
          <button :disabled="busy || page + 1 >= pageCount" @click="page++">Next page</button>
        </div>
        <div class="suggestion-media-grid">
          <article v-for="entry in pageItems" :key="entry.snapshot.id" class="suggestion-media">
            <template v-if="mediaByID.get(entry.snapshot.id)">
              <label><input v-model="state.selected" type="checkbox" :value="entry.snapshot.id" :disabled="busy" /> {{ mediaByID.get(entry.snapshot.id).title || mediaByID.get(entry.snapshot.id).filename }}</label>
              <video v-if="mediaByID.get(entry.snapshot.id).media_type === 'video'" :key="entry.snapshot.id" :src="mediaByID.get(entry.snapshot.id).stream_url" controls preload="metadata" />
              <img v-else :src="mediaByID.get(entry.snapshot.id).stream_url" :alt="mediaByID.get(entry.snapshot.id).title || mediaByID.get(entry.snapshot.id).filename" loading="lazy" />
              <p>{{ mediaByID.get(entry.snapshot.id).relative_path }}</p>
              <p>{{ entry.description }}</p>
              <p>{{ (entry.similarity * 100).toFixed(1) }}% similarity to representative · not confidence</p>
              <a :href="mediaByID.get(entry.snapshot.id).stream_url" target="_blank" rel="noopener">Open full size</a>
              <p v-if="failures[entry.snapshot.id]" role="alert">{{ failures[entry.snapshot.id] }}</p>
            </template>
          </article>
        </div>
        <p v-if="!activeItems.length">No unchanged accessible items remain in this group.</p>
      </section>
    </div>
    <p v-else-if="loaded">No suggested groups remain. Ungrouped files stay in their current categories.</p>
  </section>
</template>

<script>
import { currentSuggestionMedia, parseSuggestionReport, validCategoryName } from './categorySuggestions';
export default {
  props: { videos: { type: Array, required: true }, categories: { type: Array, required: true }, api: { type: Function, required: true } },
  emits: ['moved', 'finished'],
  data: () => ({ groups: [], states: {}, activeId: '', page: 0, query: '', busy: false, loaded: false,
    message: '', failures: {}, ungroupedCount: 0, errorCount: 0 }),
  computed: {
    mediaByID() { return new Map(this.videos.filter(item => !item.missing && this.categoryAccessible(item.category)).map(item => [item.id, item])); },
    filteredGroups() { return this.groups.filter(group => (this.states[group.id]?.name || group.suggested_name).toLowerCase().includes(this.query.toLowerCase())); },
    activeGroup() { return this.groups.find(group => group.id === this.activeId); },
    state() { return this.states[this.activeId]; },
    activeItems() { return this.activeGroup ? this.available(this.activeGroup) : []; },
    pageCount() { return Math.max(1, Math.ceil(this.activeItems.length / 12)); },
    pageItems() { return this.activeItems.slice(this.page * 12, (this.page + 1) * 12); },
    chosen() { return this.activeItems.filter(item => this.state?.selected.includes(item.snapshot.id)); },
    destinations() { return this.categories.filter(category => !category.locked || category.unlocked).map(category => category.name); },
    validDestination() { return validCategoryName(this.state?.name) && this.categoryAccessible(this.state.name.trim()); },
  },
  watch: { pageCount(value) { this.page = Math.min(this.page, value - 1); } },
  methods: {
    categoryAccessible(name) {
      const category = this.categories.find(item => item.name.toLowerCase() === name.toLowerCase());
      return !category?.locked || category.unlocked;
    },
    available(group) { return group.items.filter(item => currentSuggestionMedia(item, this.mediaByID)); },
    representatives(group) {
      const ids = [...new Set([...group.representative_ids, ...group.items.map(item => item.snapshot.id)])];
      const entries = new Map(group.items.map(item => [item.snapshot.id, item]));
      return ids.filter(id => entries.has(id) && currentSuggestionMedia(entries.get(id), this.mediaByID)).slice(0, 3).map(id => this.mediaByID.get(id));
    },
    openGroup(id) {
      if (this.busy) return;
      this.activeId = id; this.page = 0;
      if (!this.states[id]) {
        const group = this.groups.find(item => item.id === id);
        this.states[id] = { name: group.suggested_name, selected: this.available(group).map(item => item.snapshot.id), skipped: false };
      }
    },
    async importFile(event) {
      if (this.busy) return;
      const file = event.target.files?.[0];
      if (!file) return;
      this.busy = true; this.loaded = false; this.groups = []; this.states = {}; this.failures = {}; this.query = ''; this.activeId = '';
      try {
        if (file.size > 50 * 1024 * 1024) throw new Error('Report must be under 50 MB.');
        const report = parseSuggestionReport(await file.text());
        this.groups = report.groups; this.ungroupedCount = report.ungroupedCount; this.errorCount = report.errorCount; this.loaded = true;
        this.message = `${report.groups.length} groups imported. No files have moved.`;
      } catch (error) { this.message = error.message; }
      finally { this.busy = false; }
      if (this.groups.length) this.openGroup(this.groups[0].id);
    },
    skipGroup() {
      if (this.busy || !this.state) return;
      this.state.skipped = true;
      const next = this.groups.find(group => group.id !== this.activeId && !this.states[group.id]?.skipped);
      if (next) this.openGroup(next.id);
      else this.message = 'All remaining groups have been skipped. Select a group to revisit it.';
    },
    async applyGroup() {
      if (this.busy || !this.validDestination || !this.chosen.length) return;
      this.busy = true;
      const group = this.activeGroup, state = this.state, chosen = [...this.chosen], destination = state.name.trim();
      let moved = 0, failed = 0;
      this.failures = {};
      try {
        for (let offset = 0; offset < chosen.length; offset += 1000) {
          const batch = chosen.slice(offset, offset + 1000);
          const response = await this.api('/api/category-suggestions/apply', {
            method: 'POST', body: JSON.stringify({ category: destination, items: batch.map(item => item.snapshot) }),
          });
          if (!Array.isArray(response.results)) throw new Error('Invalid move response. Refresh the library before retrying.');
          for (const entry of batch) {
            const id = entry.snapshot.id, result = response.results.find(result => result.id === id);
            if (result?.success && result.video) {
              group.items = group.items.filter(item => item.snapshot.id !== id);
              state.selected = state.selected.filter(value => value !== id);
              moved++; this.$emit('moved', result.video);
            } else { this.failures[id] = result?.error || 'No result returned. Refresh the library before retrying.'; failed++; }
          }
        }
        this.message = `Moved ${moved} files to ${destination}. ${failed} failed; excluded items stayed in place.`;
      } catch (error) { this.message = `Moved ${moved} files. ${error.message} Remaining files have not been confirmed moved; refresh the library before retrying.`; }
      finally {
        this.busy = false;
        if (moved) this.$emit('finished');
        if (!group.items.length) {
          const index = this.groups.findIndex(item => item.id === group.id);
          this.groups = this.groups.filter(item => item.id !== group.id);
          delete this.states[group.id];
          if (this.groups.length) this.openGroup(this.groups[Math.min(index, this.groups.length - 1)].id);
          else this.activeId = '';
        }
        this.page = Math.min(this.page, this.pageCount - 1);
      }
    },
  },
};
</script>

<style scoped>
.category-suggestions { min-width: 0; }
.suggestion-status { min-height: 1.5em; }
.suggestion-layout { display: grid; grid-template-columns: minmax(230px, 300px) minmax(0, 1fr); gap: 1.5rem; align-items: start; }
.suggestion-groups { max-height: 80vh; overflow-y: auto; padding: .5rem; border: 1px solid var(--line); border-radius: 8px; }
.suggestion-group { display: grid; gap: .4rem; width: 100%; margin: .6rem 0; text-align: left; padding: .8rem; border: 2px solid transparent; border-radius: 8px; background: var(--panel-soft); color: var(--text); overflow-wrap: anywhere; }
.suggestion-group.active { border-color: var(--accent); }
.suggestion-thumbnails { display: flex; gap: .3rem; }
.suggestion-thumbnails img { width: 64px; height: 48px; object-fit: cover; }
.suggestion-detail { min-width: 0; }
.suggestion-actions { display: flex; flex-wrap: wrap; gap: .7rem; align-items: center; margin: 1rem 0; }
button { padding: .65rem .85rem; border-radius: 6px; }
.suggestion-media-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 1rem; }
.suggestion-media { padding: .8rem; border: 1px solid var(--line); border-radius: 8px; min-width: 0; overflow-wrap: anywhere; }
.suggestion-media img, .suggestion-media video { width: 100%; height: 220px; object-fit: contain; background: #111; }
.suggestion-media input[type=checkbox] { width: auto; margin-right: .5rem; }
@media(max-width: 1200px) { .suggestion-media-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
@media(max-width: 760px) { .suggestion-layout, .suggestion-media-grid { grid-template-columns: 1fr; } .suggestion-groups { max-height: 280px; } }
</style>
