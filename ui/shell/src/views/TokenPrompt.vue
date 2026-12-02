<script setup lang="ts">
import { ref } from 'vue'

defineProps<{
  /** The API turned the last token away; say so, or the prompt looks like a fresh visit. */
  refused?: boolean
}>()

const token = ref('')
const reveal = ref(false)
const emit = defineEmits<{ (e: 'authenticated', token: string): void }>()

function submit() {
  const value = token.value.trim()
  if (!value) return
  emit('authenticated', value)
}
</script>

<template>
  <!-- The first screen, so it carries the product's mark: a bare form on an
       empty page reads as something that failed to load. -->
  <main class="gate">
    <form class="card" @submit.prevent="submit">
      <div class="brand">
        <span class="mark" aria-hidden="true">F</span>
        <span class="wordmark">Flows</span>
      </div>
      <h1>Sign in with an API token</h1>
      <p v-if="refused" class="refused" role="alert" data-refused>
        flow-api refused that token. It may have been removed or replaced; enter a current one.
      </p>
      <p class="lede">
        flow-api authenticates every request with a bearer token, one of those listed under
        <code class="mono">tokens</code> in its configuration. Your administrator can give you one.
      </p>

      <label class="field">
        <span class="label">API token</span>
        <span class="input-row">
          <input
            v-model="token"
            class="mono"
            :type="reveal ? 'text' : 'password'"
            autocomplete="off"
            spellcheck="false"
            required
            autofocus
          />
          <button
            type="button"
            class="reveal"
            :aria-pressed="reveal"
            :aria-label="reveal ? 'Hide token' : 'Show token'"
            @click="reveal = !reveal"
          >
            {{ reveal ? 'Hide' : 'Show' }}
          </button>
        </span>
      </label>
      <button type="submit" class="btn primary submit" :disabled="!token.trim()">Continue</button>
      <p class="fine">Kept for this browser tab only, and sent only to this flow-api.</p>
    </form>
  </main>
</template>

<style scoped>
.gate {
  min-height: 100vh; display: grid; place-items: center; padding: 24px 16px; box-sizing: border-box;
  /* minmax(0, ...): the card may shrink below its widest line, which then
     scrolls inside it, rather than widening a phone page. */
  grid-template-columns: minmax(0, 480px); justify-content: center;
}
.card {
  width: 100%; max-width: 440px; box-sizing: border-box;
  display: flex; flex-direction: column; gap: 14px;
  padding: 28px; border: 1px solid var(--line); border-radius: var(--radius-lg); background: var(--surface);
}
.brand { display: flex; align-items: center; gap: 10px; }
.mark {
  width: 26px; height: 26px; border-radius: var(--radius-md); background: var(--accent); color: var(--chrome);
  font: 700 13px var(--font-data); display: grid; place-items: center;
}
.wordmark { font: 600 15px var(--font-ui); color: var(--ink); }
h1 { margin: 4px 0 0; font: 600 var(--text-page) var(--font-ui); letter-spacing: -.01em; color: var(--ink); }
.lede { margin: 0; color: var(--muted); font: 400 var(--text-body) / 1.5 var(--font-ui); }
.lede code { color: var(--ink-2); }
.refused {
  margin: 0; padding: 10px 12px; border-radius: var(--radius-md);
  background: var(--bad-tint); color: var(--bad-2); font: 400 var(--text-body) / 1.5 var(--font-ui);
}
.field { display: flex; flex-direction: column; gap: 6px; }
.label { font: 600 var(--text-label) var(--font-ui); letter-spacing: .06em; text-transform: uppercase; color: var(--muted); }
.input-row { display: flex; gap: 8px; }
.input-row input { flex: 1; min-width: 0; height: 38px; line-height: 36px; padding: 0 11px; }
.reveal {
  flex: none; padding: 0 12px; border: 1px solid var(--line-2); border-radius: var(--radius-md);
  background: var(--surface); color: var(--ink-2); font: 500 var(--text-sm) var(--font-ui); cursor: pointer;
}
.reveal:hover { border-color: var(--muted-2); color: var(--ink); }
.submit { min-height: 38px; width: 100%; }
.fine { margin: 0; color: var(--muted); font: 400 var(--text-sm) var(--font-ui); }
</style>
