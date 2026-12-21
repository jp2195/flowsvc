<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import { useRoute } from 'vue-router'
import { useQueryCache } from '@pinia/colada'
import { SAVED_KEY, createSavedQuery, useSavedQueries } from '../api/queries'
import { isRelative, suggestName } from '../lib/saved'

/**
 * Save the view on screen under a name: its link, as the URL has it now,
 * so opening it later is following that link. A view already saved says
 * so, by name.
 */
const route = useRoute()
const cache = useQueryCache()
const saved = useSavedQueries()

const link = computed(() => route.fullPath)
const already = computed(() => saved.data.value?.find((q) => q.link === link.value))

const open = ref(false)
const name = ref('')
const busy = ref(false)
const problem = ref('')
const input = ref<HTMLInputElement>()

async function start() {
  open.value = !open.value
  if (!open.value) return
  name.value = suggestName(link.value)
  problem.value = ''
  await nextTick()
  input.value?.select()
}

async function save() {
  if (!name.value.trim() || busy.value) return
  busy.value = true
  problem.value = ''
  try {
    await createSavedQuery({ name: name.value.trim(), link: link.value })
    await cache.invalidateQueries({ key: SAVED_KEY })
    open.value = false
  } catch (e) {
    problem.value = (e as Error).message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="save">
    <button
      type="button"
      class="btn"
      :aria-expanded="open"
      :title="already ? `Saved as “${already.name}”` : 'Keep this view under a name'"
      data-save-view
      @click="start"
    >
      {{ already ? 'Saved' : 'Save view' }}
    </button>
    <form v-if="open" class="pop" aria-label="Save this view" data-save-form @submit.prevent="save" @keydown.esc="open = false">
      <label class="field">
        <span>Name</span>
        <input ref="input" v-model="name" type="text" maxlength="120" required data-save-name />
      </label>
      <p class="hint" data-save-hint>
        <template v-if="already">Already saved as “{{ already.name }}”; this saves it again. </template>
        <template v-if="isRelative(link)">It keeps its window, so it shows the latest each time it is opened.</template>
        <template v-else>Its range is pinned, so it shows the same time each time it is opened.</template>
      </p>
      <p v-if="problem" class="problem" role="alert" data-save-problem>{{ problem }}</p>
      <div class="row">
        <RouterLink :to="{ name: 'flows-saved' }" class="all">All saved queries</RouterLink>
        <span class="grow"></span>
        <button type="button" class="btn" @click="open = false">Cancel</button>
        <button type="submit" class="btn primary" :disabled="busy || !name.trim()" data-save-confirm>Save</button>
      </div>
    </form>
  </div>
</template>

<style scoped>
.save { position: relative; }
.pop {
  position: absolute; right: 0; top: calc(100% + 6px); z-index: 20; width: min(380px, calc(100vw - 32px));
  display: flex; flex-direction: column; gap: 10px; padding: 14px;
  border: 1px solid var(--line); border-radius: var(--radius-lg); background: var(--surface); box-shadow: var(--shadow-pop);
}
.field { display: flex; flex-direction: column; gap: 6px; }
.field span { color: var(--muted); font: 600 var(--text-label) var(--font-ui); letter-spacing: .06em; text-transform: uppercase; }
.field input { min-height: 34px; width: 100%; }
.hint { margin: 0; color: var(--muted); font-size: var(--text-sm); }
.problem { margin: 0; color: var(--bad-2); font-size: var(--text-sm); }
.row { display: flex; align-items: center; gap: 8px; }
.grow { flex: 1; }
.all { font-size: var(--text-sm); color: var(--link); }
</style>
