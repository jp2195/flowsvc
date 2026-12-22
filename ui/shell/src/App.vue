<script setup lang="ts">
import { computed } from 'vue'
import { AppShell, PageBoundary } from '@jp2195/ui-kit'
import { modules } from './modules'
import { session, signIn, signOut } from './session'
import TokenPrompt from './views/TokenPrompt.vue'

// Every mounted module's nav, in module order.
const groups = computed(() => modules.flatMap((m) => m.nav))
const home = computed(() => groups.value[0]?.items[0]?.to ?? '/')
</script>

<template>
  <!-- No screen renders without a token: every screen's data is a gated /v1
       call, and one that rendered first would only show the refusal. -->
  <TokenPrompt v-if="!session.token" :refused="session.refused" @authenticated="signIn" />
  <AppShell v-else :brand="{ mark: 'F', name: 'Flows', to: home }" :groups="groups" storage-key="flowsvc.sidebar">
    <PageBoundary><RouterView /></PageBoundary>
    <template #foot>
      <button type="button" class="sign-out" data-sign-out @click="signOut">Sign out</button>
    </template>
  </AppShell>
</template>

<style scoped>
.sign-out {
  all: unset; cursor: pointer; color: var(--chrome-text-2); font: 500 var(--text-sm) var(--font-ui);
}
.sign-out:hover { color: var(--chrome-text); text-decoration: underline; }
.sign-out:focus-visible { outline: 2px solid var(--focus); outline-offset: 2px; border-radius: 2px; }
</style>
