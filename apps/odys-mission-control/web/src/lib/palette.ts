// Pure helpers of the command palette (G4.5): fuzzy matching, time and
// trace-id parsing, and the one-shot topology focus request.

// fuzzy scores how well q matches s: each whitespace-separated word of q
// must match, in any order; per word a prefix beats a substring, which
// beats an in-order subsequence. null means no match. Matching ignores
// case; shorter targets win ties.
export function fuzzy(q: string, s: string): number | null {
  const words = q.trim().toLowerCase().split(/\s+/).filter(Boolean)
  const b = s.toLowerCase()
  let total = 0
  for (const w of words) {
    const v = word(w, b)
    if (v === null) return null
    total += v
  }
  return total
}

function word(a: string, b: string): number | null {
  if (b.startsWith(a)) return 3000 - b.length
  const i = b.indexOf(a)
  if (i >= 0) return 2000 - i - b.length
  let j = 0
  let gaps = 0
  let last = -1
  for (let k = 0; k < b.length && j < a.length; k++) {
    if (b[k] === a[j]) {
      if (last >= 0) gaps += k - last - 1
      last = k
      j++
    }
  }
  return j === a.length ? 1000 - gaps - b.length : null
}

// parseTime reads "T+04:30", "4:30", "1:02:03", "270s" or "270" as seconds
// since the window start; anything else is null.
export function parseTime(q: string): number | null {
  const s = q.trim().replace(/^t\+?/i, '')
  let m = /^(\d{1,4}(?:\.\d+)?)s?$/.exec(s)
  if (m) return Number(m[1])
  m = /^(?:(\d{1,3}):)?(\d{1,3}):(\d{2}(?:\.\d+)?)$/.exec(s)
  if (!m) return null
  const sec = Number(m[3])
  if (sec >= 60) return null
  return Number(m[1] ?? 0) * 3600 + Number(m[2]) * 60 + sec
}

export const TRACE_ID = /^[0-9a-f]{32}$/

// A focus request asks the topology to bring a service into view and open
// its cluster. It survives a view switch: the topology takes it when it
// mounts.
let pending: string | null = null
export const FOCUS_EVENT = 'odys:focus-service'
export function requestFocus(service: string) {
  pending = service
  window.dispatchEvent(new CustomEvent(FOCUS_EVENT, { detail: service }))
}
export function takeFocus(): string | null {
  const s = pending
  pending = null
  return s
}
