import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import DataTable, { type Column } from './DataTable.vue'

type Row = {
  name: string
  bytes: number | null
}

const rows: Row[] = [
  { name: 'edge10', bytes: 30 },
  { name: 'edge9', bytes: null },
  { name: 'edge2', bytes: 100 },
]

const columns: Column<Row>[] = [
  { id: 'name', header: 'Exporter', sortable: true, width: '60%' },
  { id: 'bytes', header: 'Bytes', numeric: true, sortable: true },
]

// Props loosely typed: a generic SFC's props cannot be named from outside,
// and the cases below pass partial sets on purpose.
function table(props: Record<string, unknown> = {}, slots: Record<string, string> = {}) {
  return mount(DataTable, { props: { columns, rows, ...props } as never, slots })
}

const names = (w: ReturnType<typeof table>) => w.findAll('tbody tr').map((tr) => tr.find('td').text())

describe('DataTable', () => {
  it('renders a row per row and a cell per column, numbers right-aligned', () => {
    const w = table()
    expect(w.findAll('tbody tr')).toHaveLength(3)
    expect(w.findAll('th').map((th) => th.text())).toEqual(['Exporter', 'Bytes'])
    expect(w.findAll('tbody tr')[2].findAll('td')[1].classes()).toContain('num')
  })

  it('sizes columns through a colgroup', () => {
    const w = table({ minWidth: '900px' })
    expect(w.find('col').attributes('style')).toContain('width: 60%')
    expect(w.find('table').attributes('style')).toContain('min-width: 900px')
  })

  // Four states that must not be confusable: an error is "we do not know",
  // an empty result is "there is nothing".
  it('shows an error instead of rows, and never as an empty table', () => {
    const w = table({ rows: [], error: new Error('the query exceeded the memory limit') })
    expect(w.find('[role=alert]').text()).toBe('the query exceeded the memory limit')
    expect(w.find('[data-empty]').exists()).toBe(false)
  })

  it('blanks the table for loading only while it has no rows', () => {
    expect(table({ rows: [], loading: true }).find('.loading').exists()).toBe(true)
    const refetching = table({ loading: true })
    expect(refetching.find('.loading').exists()).toBe(false)
    expect(refetching.findAll('tbody tr')).toHaveLength(3)
  })

  it('says whether the filter or the answer emptied the table', () => {
    expect(table({ rows: [], emptyHint: 'No flows in the last hour.' }).find('[data-empty]').text()).toContain(
      'No flows in the last hour.',
    )
    expect(table({ rows: [], filteredOut: 2 }).find('[data-filtered-empty]').text()).toContain('hiding 2 rows')
  })

  it('sorts ascending, then descending, then back to the order given; blanks last both ways', async () => {
    const w = table()
    const bytes = w.findAll('th button')[1]
    await bytes.trigger('click')
    expect(names(w)).toEqual(['edge10', 'edge2', 'edge9'])
    expect(w.findAll('th')[1].attributes('aria-sort')).toBe('ascending')
    await bytes.trigger('click')
    expect(names(w)).toEqual(['edge2', 'edge10', 'edge9'])
    await bytes.trigger('click')
    expect(names(w)).toEqual(['edge10', 'edge9', 'edge2'])
  })

  it('compares digit runs as numbers', async () => {
    const w = table()
    await w.findAll('th button')[0].trigger('click')
    expect(names(w)).toEqual(['edge2', 'edge9', 'edge10'])
  })

  it('withholds sorting from a partial answer', () => {
    const w = table({ partial: true })
    expect(w.findAll('th button')).toHaveLength(0)
    expect(w.findAll('th')[0].attributes('aria-sort')).toBeUndefined()
  })

  it('renders the cell slot in place of the raw value', () => {
    const w = table({}, { 'cell-name': '<template #cell-name="{ row }">exporter:{{ row.name }}</template>' })
    expect(w.find('tbody td').text()).toBe('exporter:edge10')
  })

  it('shows the footer with an answer, and not under an error', () => {
    expect(table({}, { footer: 'rollup_1m, 1h' }).find('.footer').text()).toBe('rollup_1m, 1h')
    expect(table({ error: new Error('down') }, { footer: 'rollup_1m, 1h' }).find('.footer').exists()).toBe(false)
  })
})
