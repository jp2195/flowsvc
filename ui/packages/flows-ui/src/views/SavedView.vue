<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import { useQueryCache } from '@pinia/colada'
import { DataTable, Notice, ScreenHeader, type Column } from '@jp2195/ui-kit'
import { SAVED_KEY, changeSavedQuery, createSavedQuery, removeSavedQuery, useSavedQueries } from '../api/queries'
import type { SavedQuery } from '../api/generated'
import { describe, screenOf } from '../lib/saved'
import { utcClock } from '../lib/format'

/**
 * The tenant's saved views, by name: each opens its link. Any token may
 * save one; its creator or an editor rename or delete it, and flow-api
 * says so when this token may not. A deletion can be undone, by saving
 * the same name and link again.
 */
const cache = useQueryCache()
const saved = useSavedQueries()
const refresh = () => cache.invalidateQueries({ key: SAVED_KEY })

type Row = SavedQuery & Record<string, unknown>
const rows = computed<Row[]>(() => (saved.data.value ?? []) as Row[])
const columns: Column<Row>[] = [
  { id: 'name', header: 'Name', wrap: true, sortable: true, sortValue: (r) => r.name.toLowerCase() },
  { id: 'link', header: 'Shows', wrap: true, sortable: true, sortValue: (r) => screenOf(r.link) },
  { id: 'updated_by', header: 'Changed by', width: '104px', sortable: true },
  { id: 'updated_at', header: 'Changed (UTC)', width: '136px', sortable: true },
  { id: 'id', header: '', width: '156px' },
]

const problem = ref('')
const busy = ref(false)
async function act(fn: () => Promise<unknown>) {
  busy.value = true
  problem.value = ''
  try {
    await fn()
    await refresh()
    return true
  } catch (e) {
    problem.value = (e as Error).message
    return false
  } finally {
    busy.value = false
  }
}

// Renaming one row at a time, in place.
const editing = ref<string>()
const newName = ref('')
// A function ref: the field is in DataTable's slot, rendered once per row.
let field: HTMLInputElement | null = null
const setField = (el: unknown) => (field = el as HTMLInputElement | null)
async function rename(q: SavedQuery) {
  editing.value = q.id
  newName.value = q.name
  confirming.value = undefined
  await nextTick()
  field?.select()
}
async function commitRename(q: SavedQuery) {
  if (!newName.value.trim()) return
  if (await act(() => changeSavedQuery(q.id, { name: newName.value.trim(), link: q.link }))) editing.value = undefined
}

// Deleting asks once, in the row, and can be undone after.
const confirming = ref<string>()
const deleted = ref<SavedQuery>()
async function remove(q: SavedQuery) {
  let was: SavedQuery | undefined
  if (await act(async () => (was = await removeSavedQuery(q.id)))) {
    confirming.value = undefined
    deleted.value = was
  }
}
async function undo() {
  const q = deleted.value
  if (q && (await act(() => createSavedQuery({ name: q.name, link: q.link })))) deleted.value = undefined
}

/** "21 Dec, 05:07", with the year only when it is not this one. */
const changed = (iso: string) => {
  const d = new Date(iso)
  const year = d.getUTCFullYear() === new Date().getUTCFullYear() ? '' : ` ${d.getUTCFullYear()}`
  return `${d.getUTCDate()} ${d.toLocaleDateString('en-US', { month: 'short', timeZone: 'UTC' })}${year}, ${utcClock(d)}`
}
</script>

<template>
  <div class="page">
    <ScreenHeader :eyebrow="['Flows', 'this tenant']" title="Saved queries">
      <template #lede>
        Views saved with Save view on the Explorer, Flow search and Site to site, by name. Each opens as it was saved; one saved with a
        window shows the latest each time.
      </template>
    </ScreenHeader>

    <Notice v-if="saved.error.value" tone="bad" data-problem>{{ saved.error.value.message }}</Notice>
    <Notice v-if="problem" tone="bad" data-action-problem>{{ problem }}</Notice>
    <Notice v-if="deleted" tone="info" data-deleted>
      Deleted “{{ deleted.name }}”.
      <button type="button" class="btn small" :disabled="busy" data-undo @click="undo">Undo</button>
    </Notice>

    <p v-if="!saved.data.value && !saved.error.value" class="muted" data-loading>Reading saved queries…</p>
    <p v-else-if="saved.data.value && !rows.length" class="empty-state" data-none>
      Nothing saved yet. Save view, on the Explorer, Flow search or Site to site, keeps the view on screen here.
    </p>
    <DataTable v-else-if="saved.data.value" :columns="columns" :rows="rows" min-width="680px" data-saved>
      <template #cell-name="{ row }">
        <form v-if="editing === row.id" class="rename" @submit.prevent="commitRename(row)" @keydown.esc="editing = undefined">
          <input :ref="setField" v-model="newName" type="text" maxlength="120" aria-label="New name" data-rename-input />
          <button type="submit" class="btn small primary" :disabled="busy || !newName.trim()" data-rename-save>Save</button>
          <button type="button" class="btn small" @click="editing = undefined">Cancel</button>
        </form>
        <RouterLink v-else :to="row.link" class="value-link name" data-open>{{ row.name }}</RouterLink>
      </template>
      <template #cell-link="{ row }">
        <span class="shows"><b>{{ screenOf(row.link) }}</b> <span class="muted">{{ describe(row.link) }}</span></span>
      </template>
      <template #cell-updated_at="{ row }">{{ changed(row.updated_at) }}</template>
      <template #cell-id="{ row }">
        <span v-if="confirming === row.id" class="acts" data-confirm>
          Delete?
          <button type="button" class="btn small" :disabled="busy" data-delete-yes @click="remove(row)">Delete</button>
          <button type="button" class="btn small" @click="confirming = undefined">Keep</button>
        </span>
        <span v-else-if="editing !== row.id" class="acts">
          <button type="button" class="btn small" data-rename @click="rename(row)">Rename</button>
          <button type="button" class="btn small" data-delete @click="confirming = row.id">Delete</button>
        </span>
        <span v-else></span>
      </template>
      <template #footer>{{ rows.length }} saved {{ rows.length === 1 ? 'query' : 'queries' }}; a tenant keeps up to 500.</template>
    </DataTable>
  </div>
</template>

<style scoped>
.page { padding: var(--page-y) var(--page-x); display: flex; flex-direction: column; gap: var(--space-4); min-width: 0; }
.muted { color: var(--muted); }
.shows { display: flex; flex-direction: column; }
.name { overflow-wrap: anywhere; }
.shows b { font-weight: 500; color: var(--ink-2); }
.rename { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
.rename input { min-height: 30px; flex: 1 1 100%; min-width: 0; }
.acts { display: inline-flex; gap: 6px; align-items: center; justify-content: flex-end; width: 100%; }
</style>
