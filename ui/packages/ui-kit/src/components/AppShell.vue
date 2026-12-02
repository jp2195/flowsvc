<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, type RouteLocationRaw } from 'vue-router'

/** One screen in the nav. `icon` is one SVG path, drawn at 16px in currentColor. */
export interface NavItem {
  to: string
  label: string
  icon: string
}

/** A group of screens, labeled by the question they answer. */
export interface NavGroup {
  label: string
  items: NavItem[]
}

const props = defineProps<{
  /** The product the chrome names: a one-letter mark, a wordmark, and where it links. */
  brand: { mark: string; name: string; to: string }
  /**
   * The nav, grouped by the question a screen answers. Flat tabs in one bar
   * mix health, inventory and history, and on a laptop the bar wraps;
   * groups also give each screen a place in the breadcrumb.
   */
  groups: NavGroup[]
  /** Where the rail choice is remembered, per product. */
  storageKey?: string
}>()

// Optional: AppShell's own tests mount it without a router.
const route = useRoute() as ReturnType<typeof useRoute> | undefined

/** Active for the screen itself and anything under it (/peers/:router/:peer). */
function isActive(to: string): boolean {
  const path = route?.path ?? ''
  return path === to || path.startsWith(`${to}/`)
}

/**
 * The trail above a screen that has a parent, from its route's
 * `meta.crumbs`. A top-level screen has none: the sidebar already says
 * where it is, and a one-item trail would only repeat the title.
 */
const crumbs = computed<{ label: string; to?: RouteLocationRaw }[]>(() => {
  const make = route?.meta.crumbs
  return typeof make === 'function' ? make(route!) : []
})

// The phone layout folds the nav behind a menu button. Following a link
// closes it, or the screen you asked for would open hidden under the menu.
const menuOpen = ref(false)
watch(
  () => route?.fullPath,
  () => (menuOpen.value = false),
)

/**
 * Folded to a rail of icons, for the screens whose tables want every pixel.
 * Remembered per browser: a convenience, so storage that is blocked or
 * cleared only means the sidebar starts open.
 */
const railKey = computed(() => props.storageKey ?? `${props.brand.name.toLowerCase()}.sidebar`)
function readRail(): boolean {
  try {
    return localStorage.getItem(railKey.value) === 'rail'
  } catch {
    return false
  }
}
const rail = ref(readRail())
watch(rail, (v) => {
  try {
    if (v) localStorage.setItem(railKey.value, 'rail')
    else localStorage.removeItem(railKey.value)
  } catch {
    /* storage blocked: the choice lasts until reload */
  }
})
</script>

<template>
  <div class="shell" :class="{ rail }">
    <!-- The column carries the chrome's color the full height of the page;
         the aside inside it sticks to the viewport. -->
    <div class="side-col">
    <aside class="side" :class="{ open: menuOpen }">
      <div class="brand-row">
        <RouterLink :to="brand.to" class="brand">
          <span class="mark" aria-hidden="true">{{ brand.mark }}</span>
          <span class="wordmark">{{ brand.name }}</span>
        </RouterLink>
        <!-- Chrome, not a dismissible toast: a warning the product needs
             always in view, such as a deployment open to anyone. -->
        <slot name="badge" />
        <button
          type="button"
          class="menu"
          :aria-expanded="menuOpen"
          aria-controls="primary-nav"
          @click="menuOpen = !menuOpen"
        >
          <svg width="18" height="18" viewBox="0 0 16 16" aria-hidden="true">
            <path v-if="menuOpen" d="M3.5 3.5l9 9M12.5 3.5l-9 9" />
            <path v-else d="M2 4h12M2 8h12M2 12h12" />
          </svg>
          <span class="sr-only">Menu</span>
        </button>
      </div>

      <div id="primary-nav" class="drawer">
        <nav class="nav" aria-label="Primary">
          <div v-for="g in groups" :key="g.label" class="group">
            <p class="group-label">{{ g.label }}</p>
            <RouterLink
              v-for="item in g.items"
              :key="item.to"
              :to="item.to"
              class="nav-item"
              :class="{ on: isActive(item.to) }"
              :aria-current="isActive(item.to) ? 'page' : undefined"
              :title="rail ? item.label : undefined"
            >
              <svg class="icon" width="16" height="16" viewBox="0 0 16 16" aria-hidden="true">
                <path :d="item.icon" />
              </svg>
              <span class="label">{{ item.label }}</span>
            </RouterLink>
          </div>
        </nav>

        <div class="foot">
          <!-- The product's own status and links, kept out of the nav. -->
          <div class="foot-slot"><slot name="foot" /></div>
          <button type="button" class="nav-item fold" :aria-pressed="rail" :title="rail ? 'Expand sidebar' : undefined" @click="rail = !rail">
            <svg class="icon" width="16" height="16" viewBox="0 0 16 16" aria-hidden="true">
              <path :d="rail ? 'M6 4l4 4-4 4' : 'M10 4L6 8l4 4'" />
            </svg>
            <span class="label">Collapse sidebar</span>
          </button>
        </div>
      </div>
    </aside>
    </div>

    <main class="main">
      <nav v-if="crumbs.length" class="crumbs" aria-label="Breadcrumb">
        <template v-for="(c, i) in crumbs" :key="i">
          <span v-if="i > 0" class="sep" aria-hidden="true">/</span>
          <RouterLink v-if="c.to" :to="c.to">{{ c.label }}</RouterLink>
          <span v-else aria-current="page">{{ c.label }}</span>
        </template>
      </nav>
      <slot />
    </main>
  </div>
</template>

<style scoped>
/* A column of nav beside the screen. The aside is a flex item that sticks
   to the viewport and scrolls on its own, so the nav stays reachable at the
   bottom of a long table. Below 900px it becomes a bar across the top with
   the nav folded behind a menu button. */
.shell { display: flex; min-height: 100vh; }
.side-col { flex: 0 0 228px; background: var(--chrome); }
.side {
  box-sizing: border-box;
  position: sticky; top: 0; height: 100vh; overflow-y: auto;
  background: var(--chrome); color: var(--chrome-text);
  padding: 14px 12px; display: flex; flex-direction: column; gap: 14px;
  scrollbar-width: thin; scrollbar-color: var(--chrome-2) transparent;
}
.main { flex: 1; min-width: 0; }

.brand-row { display: flex; align-items: center; gap: var(--space-2); flex-wrap: wrap; }
.brand { display: flex; align-items: center; gap: 10px; padding: 2px 6px; text-decoration: none; }
.mark {
  width: 24px; height: 24px; border-radius: var(--radius-md);
  background: var(--accent); color: var(--chrome);
  font: 700 12px var(--font-data); display: grid; place-items: center;
}
.wordmark { font: 600 15px var(--font-ui); color: var(--on-dark); letter-spacing: .01em; }
.menu {
  display: none; margin-left: auto; width: 40px; height: 40px; padding: 0;
  border: 0; border-radius: var(--radius-md); background: transparent;
  color: var(--chrome-text); cursor: pointer; place-items: center;
}
.menu svg { fill: none; stroke: currentColor; stroke-width: 1.6; stroke-linecap: round; }

.drawer { display: flex; flex-direction: column; gap: 14px; flex: 1; }
.nav { display: flex; flex-direction: column; gap: var(--space-3); }
.group { display: flex; flex-direction: column; gap: 1px; }
.group-label {
  margin: 0 0 var(--space-1); padding: 0 10px;
  font: 600 var(--text-label) var(--font-ui); letter-spacing: .08em; text-transform: uppercase;
  color: var(--chrome-text-2);
}
.nav-item {
  display: flex; align-items: center; gap: 10px; min-height: 34px; padding: 0 10px;
  border-radius: var(--radius-md); color: var(--chrome-text-2); text-decoration: none;
  font: 500 var(--text-body) var(--font-ui); white-space: nowrap;
}
.nav-item:hover { background: var(--chrome-2); color: var(--chrome-text); }
.nav-item.on { background: var(--chrome-2); color: var(--on-dark); box-shadow: inset 2px 0 0 var(--focus); }
.icon { flex: none; fill: none; stroke: currentColor; stroke-width: 1.5; stroke-linecap: round; stroke-linejoin: round; }

.foot {
  margin-top: auto; padding-top: var(--space-3); border-top: 1px solid var(--chrome-2);
  display: flex; flex-direction: column; gap: var(--space-2);
}
.foot-slot { padding: 0 10px; color: var(--chrome-text-2); font: 400 var(--text-sm) var(--font-ui); }
.foot-slot:empty { display: none; }
.fold { border: 0; background: none; cursor: pointer; width: 100%; text-align: left; }

/* The rail: icons only. Labels stay in the DOM, visually hidden, so a
   screen reader still reads "Peers"; a hover title names each icon. */
.rail .side-col { flex-basis: 60px; }
.rail .side { padding-inline: 8px; align-items: center; }
.rail .wordmark, .rail .group-label, .rail .foot-slot { display: none; }
.rail .label { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0 0 0 0); white-space: nowrap; }
.rail .brand-row { justify-content: center; }
.rail .nav-item { justify-content: center; padding: 0; width: 40px; }
.rail .group + .group { padding-top: var(--space-2); border-top: 1px solid var(--chrome-2); }
.rail .foot { align-items: center; }

.crumbs {
  display: flex; flex-wrap: wrap; align-items: center; gap: 6px;
  padding: var(--page-y) var(--page-x) 0; margin-bottom: calc(-1 * var(--page-y) + var(--space-2)); font: 400 var(--text-sm) var(--font-ui); color: var(--muted);
}
.crumbs [aria-current] { color: var(--ink); font-family: var(--font-data); }
/* Where this page sits, not somewhere to go next: quiet until pointed at. */
.crumbs a { font-family: var(--font-data); color: var(--muted); text-decoration: none; }
.crumbs a:hover { color: var(--ink); text-decoration: underline; text-decoration-color: var(--muted-2); }
.sep { color: var(--muted-2); }
.sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0 0 0 0); white-space: nowrap; }

@media (max-width: 900px) {
  .shell { flex-direction: column; }
  /* The rail is a desktop affordance; a phone has the menu instead. */
  .side-col, .rail .side-col { flex: none; position: sticky; top: 0; z-index: 5; }
  .side { position: static; height: auto; max-height: 100vh; padding: 8px 12px; gap: 0; }
  .rail .side { align-items: stretch; padding-inline: 12px; }
  .rail .wordmark, .rail .group-label, .rail .foot-slot { display: revert; }
  .rail .label { position: static; width: auto; height: auto; overflow: visible; clip: auto; }
  .fold { display: none; }
  .rail .nav-item { justify-content: flex-start; padding: 0 10px; width: auto; }
  .menu { display: grid; }
  .drawer { display: none; padding: 12px 0 8px; }
  .side.open .drawer { display: flex; }
}
</style>
