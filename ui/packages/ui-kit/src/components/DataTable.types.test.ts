import { describe, expect, it } from 'vitest'
import type { Column } from './DataTable.vue'

// Compile-time assertions, pinned the only way a type can be pinned: with
// `@ts-expect-error`. An UNUSED @ts-expect-error is itself a TypeScript error,
// so if `Column.id` ever loosens back to `string`, these directives stop
// suppressing anything and `vue-tsc` fails. The pin is the directive; the
// runtime assertions below only keep the values referenced.
//
// The property guarded is the one a generated client is FOR: a field moving
// in the contract should surface as a compile error in a table's column
// definitions, not as a blank cell in production.

// Type aliases, as the generated client emits them: an interface has no
// index signature, so it would not satisfy Record<string, unknown>.
type Exporter = {
  ip: string
  flows_per_second: number
}
type Interface = {
  if_index: number
}

const exporterColumns: Column<Exporter>[] = [
  { id: 'ip', header: 'Exporter' },
  { id: 'flows_per_second', header: 'Flows/s', numeric: true },
]

const interfaceColumns: Column<Interface>[] = [{ id: 'if_index', header: 'ifIndex' }]

const invented: Column<Exporter>[] = [
  // @ts-expect-error 'uptime' is not a field on Exporter.
  { id: 'uptime', header: 'Uptime' },
]

const wrongEntity: Column<Exporter>[] = [
  // @ts-expect-error 'if_index' is real, but it belongs to Interface. A real
  // field from the WRONG entity is the likelier mistake of the two.
  { id: 'if_index', header: 'ifIndex' },
]

describe('Column<Row>', () => {
  it('accepts ids that are fields of the row entity', () => {
    expect(exporterColumns.map((c) => c.id)).toEqual(['ip', 'flows_per_second'])
    expect(interfaceColumns[0].id).toBe('if_index')
  })

  it('rejects invented ids and ids from another entity (see @ts-expect-error above)', () => {
    expect(invented).toHaveLength(1)
    expect(wrongEntity).toHaveLength(1)
  })
})
