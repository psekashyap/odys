import { describe, expect, it } from 'vitest'
import { fuzzy, parseTime, TRACE_ID } from './palette'

describe('command palette helpers', () => {
  it('ranks prefix over substring over subsequence', () => {
    const p = fuzzy('svc-01', 'svc-012')!
    const s = fuzzy('012', 'svc-012')!
    const q = fuzzy('sv12', 'svc-012')!
    expect(p).toBeGreaterThan(s)
    expect(s).toBeGreaterThan(q)
    expect(fuzzy('zz', 'svc-012')).toBeNull()
    expect(fuzzy('', 'anything')).toBe(0)
  })
  it('is case-insensitive and prefers shorter targets', () => {
    expect(fuzzy('WORLD', 'World view')).not.toBeNull()
    expect(fuzzy('svc', 'svc-1')!).toBeGreaterThan(fuzzy('svc', 'svc-100')!)
  })
  it('matches words in any order, all of them', () => {
    expect(fuzzy('view brain', 'Brain view')).not.toBeNull()
    expect(fuzzy('brain view', 'Brain view')!).toBeGreaterThan(fuzzy('view', 'Brain view')!)
    expect(fuzzy('view zebra', 'Brain view')).toBeNull()
  })
  it.each([
    ['T+04:30', 270],
    ['t+4:30', 270],
    ['4:30', 270],
    ['1:02:03', 3723],
    ['270s', 270],
    ['270', 270],
    ['12.5', 12.5],
  ])('parses %s as %d s', (q, want) => expect(parseTime(q)).toBe(want))
  it.each(['', 'abc', '4:75', '4:3', '-5', 'T+'])('refuses %s', (q) => expect(parseTime(q)).toBeNull())
  it('recognises trace ids', () => {
    expect(TRACE_ID.test('0123456789abcdef0123456789abcdef')).toBe(true)
    expect(TRACE_ID.test('0123456789ABCDEF0123456789abcdef')).toBe(false)
    expect(TRACE_ID.test('0123')).toBe(false)
  })
})
