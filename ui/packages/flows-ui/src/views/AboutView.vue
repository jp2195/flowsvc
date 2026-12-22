<script setup lang="ts">
import { computed } from 'vue'
import { DataTable, ScreenHeader, type Column } from '@jp2195/ui-kit'
import { useCatalog, useModule } from '../api/queries'
import { dimensionLabel } from '../lib/dimensions'
import type { Catalog } from '../api/generated'

/**
 * What this flow-api is, and the dimensions its queries take. Each by the
 * name the screens use and the one a query sends.
 */
type DimensionRow = Catalog['dimensions'][number] & { label: string }

const mod = useModule()
const catalog = useCatalog()

const columns: Column<DimensionRow>[] = [
  { id: 'label', header: 'Dimension', width: '170px', sortable: true },
  { id: 'name', header: 'In the API', mono: true, width: '140px', sortable: true },
  { id: 'type', header: 'Type', width: '90px', sortable: true },
  { id: 'rollup', header: 'In rollups', width: '110px', sortable: true },
  { id: 'description', header: 'Description', wrap: true },
]

const rows = computed(() => (catalog.data.value?.dimensions ?? []).map((d) => ({ ...d, label: dimensionLabel(d.name) })))

/** The module's facts, once both answers are in. */
const counts = computed(() => {
  const m = mod.data.value
  const c = catalog.data.value
  if (!m || !c) return []
  return [
    { key: 'version', label: 'Version', value: m.version },
    { key: 'dimensions', label: 'Dimensions', value: String(c.dimensions.length) },
    { key: 'raw-range', label: 'Raw range', value: `${Math.round(c.max_raw_range_seconds / 86400)} d` },
  ]
})

/** What this build can do beyond queries: exports, when configured. */
const capabilities = computed(() => mod.data.value?.capabilities ?? [])
</script>

<template>
  <div class="page">
    <ScreenHeader :eyebrow="['Flows']" title="About" :counts="counts" />
    <p class="lede">
      The dimensions flow queries group and filter by.
      <template v-if="mod.data.value">
        <span v-if="capabilities.length" data-capabilities>This flow-api also offers {{ capabilities.join(', ') }}.</span>
        <span v-else data-capabilities>This flow-api offers queries only.</span>
      </template>
    </p>
    <p v-if="mod.error.value" class="error" role="alert">{{ mod.error.value.message }}</p>

    <DataTable
      :columns="columns"
      :rows="rows"
      :loading="catalog.isPending.value"
      :error="catalog.error.value ?? undefined"
      min-width="860px"
    >
      <template #cell-rollup="{ row }">{{ row.rollup ? 'yes' : 'raw only' }}</template>
    </DataTable>
  </div>
</template>

<style scoped>
.page { padding: var(--page-y) var(--page-x); display: flex; flex-direction: column; gap: var(--space-4); }
.lede { margin: 0; max-width: 65ch; color: var(--muted); font: 400 var(--text-body) / 1.5 var(--font-ui); }
.error { margin: 0; color: var(--bad-2); font: 400 var(--text-body) var(--font-ui); }
</style>
