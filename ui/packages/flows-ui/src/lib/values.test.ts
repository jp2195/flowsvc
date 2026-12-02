import { describe, expect, it } from 'vitest'
import { parseValue } from './values'

describe('parseValue', () => {
  it('reads values the way an operator writes them', () => {
    expect(parseValue('src_as', 'integer', 'in', 'AS64496')).toEqual({ value: 64496 })
    expect(parseValue('dst_port', 'integer', 'in', ' 443, ')).toEqual({ value: 443 })
    expect(parseValue('proto', 'integer', 'in', 'TCP')).toEqual({ value: 6 })
    expect(parseValue('src_addr', 'ip', 'in', '2001:db8::1')).toEqual({ value: '2001:db8::1' })
    expect(parseValue('src_addr', 'ip', 'in_cidr', '10.0.0.0/8')).toEqual({ value: '10.0.0.0/8' })
    expect(parseValue('dst_site', 'string', 'in', 'ams1')).toEqual({ value: 'ams1' })
  })

  it('says what is wrong before a round trip would', () => {
    expect(parseValue('dst_port', 'integer', 'in', 'https')).toEqual({ problem: 'Destination port: "https" is not a whole number.' })
    expect(parseValue('src_addr', 'ip', 'in', '10.0.0.0/8')).toEqual({
      problem: 'Source address: "10.0.0.0/8" is not an address. To match a block, choose "is in prefix".',
    })
    expect(parseValue('src_addr', 'ip', 'in_cidr', '10.0.0.1')).toEqual({ problem: 'Source address: "10.0.0.1" is not a prefix, such as 10.0.0.0/8.' })
  })
})
