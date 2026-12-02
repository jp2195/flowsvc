// The shared kit: what every module's screens and the shell are built from.
// A module imports from here, never from another module.

export { default as AppShell } from './components/AppShell.vue'
export type { NavGroup, NavItem } from './components/AppShell.vue'
export { default as DataTable } from './components/DataTable.vue'
export type { Column } from './components/DataTable.vue'
export { default as Notice } from './components/Notice.vue'
export { default as ScreenHeader } from './components/ScreenHeader.vue'
export { default as StatTile } from './components/StatTile.vue'
export { default as WindowPicker } from './components/WindowPicker.vue'
export { formatClock, formatFreshness, formatTimeOfDay } from './lib/formatClock'
export { formatCount } from './lib/formatCount'
export { ticks } from './lib/ticks'
export { default as StackedAreaChart } from './components/StackedAreaChart.vue'
export type { ChartSeries } from './components/StackedAreaChart.vue'
export * from './lib/formatRate'
export type { ModuleContext, ModuleDefinition, ModuleSetting, TokenProvider } from './module'
