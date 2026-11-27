import { expect, test, type Page } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'
import { SERVERS, shotDir } from './env'

// G4.3 scrub latency. One sample is the time from the input event's own
// timestamp (trusted Playwright input) to the moment the DOM it causes is
// committed and laid out: the cursor's aria-valuenow mutation is observed,
// layout is forced, and the clock is read. Every perspective component that
// follows the cursor renders in that same commit. 120 keyboard steps and 60
// pointer-drag steps per fixture and view; p95 < 20 ms is asserted.
//
// Presentation is measured beside it (G4 closure), never instead of it:
// - frame cadence: requestAnimationFrame intervals over the whole scrub,
//   p95 < 20 ms asserted (on time at 60 Hz);
// - a second, paced scrub (60 keys, one every 50 ms, as fast as a person
//   holds an arrow key) under CDP tracing. Input to next paint is the Event
//   Timing duration of each keydown (to the next frame presented after its
//   handlers; 8 ms granularity). Only keydown is eligible: Event Timing does
//   not expose pointermove, so the pointer drag has input-to-DOM and frame
//   cadence only. The API reports only events of 16 ms or more; the report
//   gives how many of the keydowns were reported and the distribution of
//   those, and estimates nothing for the rest. The compositor's presented
//   (DrawFrame) and dropped (DroppedFrame) frames are counted, UNAVAILABLE
//   (never a pass) when the browser emits no frame events. The fast scrub
//   above sends several keys per frame, so its keydowns queue behind one
//   another and their input-to-paint says nothing about the app.

// Playwright's trace recorder snapshots the whole DOM after every input
// action; on the Brain view (a 9,600-cell matrix and two record lists) that
// alone blocks the page for tens of milliseconds per step and drops frames
// that the application does not drop. Measured specs run without it.
test.use({ trace: 'off' })

interface Stats {
  n: number
  p50: number
  p95: number
  p99: number
  max: number
}

const stats = (xs: number[]): Stats => {
  const s = [...xs].sort((a, b) => a - b)
  const q = (p: number) => s[Math.min(s.length - 1, Math.floor(p * s.length))]!
  return { n: s.length, p50: q(0.5), p95: q(0.95), p99: q(0.99), max: s[s.length - 1]! }
}

async function instrument(page: Page) {
  await page.evaluate(() => {

    const svg = document.querySelector('[data-testid=chronostrip-svg]')!
    const w = window as unknown as { __lat: number[]; __pending: number[]; __frames: number[] }
    w.__lat = []
    w.__pending = []
    w.__frames = []
    for (const type of ['keydown', 'pointermove']) {
      window.addEventListener(
        type,
        (e) => {
          if ((e.target as Element | null)?.closest?.('[data-testid=chronostrip-svg]') && (type === 'keydown' || (e as PointerEvent).buttons)) w.__pending.push(e.timeStamp)
        },
        true,
      )
    }
    new MutationObserver(() => {
      void document.body.offsetHeight
      const now = performance.now()
      for (const ts of w.__pending) w.__lat.push(now - ts)
      w.__pending = []
    }).observe(svg, { attributes: true, attributeFilter: ['aria-valuenow'] })
    let last = performance.now()
    const tick = (t: number) => {
      w.__frames.push(t - last)
      last = t
      requestAnimationFrame(tick)
    }
    requestAnimationFrame(tick)
  })
}

async function scrub(page: Page): Promise<{ latency: Stats; frames: Stats; longFrames: number }> {
  await instrument(page)
  const svg = page.getByTestId('chronostrip-svg')
  await svg.focus()
  // keyboard: 120 steps of one capture step, bouncing inside the window
  for (let i = 0; i < 120; i++) await page.keyboard.press(Math.floor(i / 12) % 2 === 0 ? 'ArrowRight' : 'ArrowLeft')
  // pointer: drag the cursor across the strip in 60 moves
  const box = (await svg.boundingBox())!
  const x0 = box.x + 120
  const x1 = box.x + box.width - 40
  const y = box.y + box.height / 2
  await page.mouse.move(x0, y)
  await page.mouse.down()
  for (let i = 1; i <= 60; i++) await page.mouse.move(x0 + ((x1 - x0) * i) / 60, y)
  await page.mouse.up()
  await page.waitForTimeout(200)
  const r = await page.evaluate(() => {
    const w = window as unknown as { __lat: number[]; __frames: number[] }
    return { lat: w.__lat, frames: w.__frames.slice(5) }
  })
  return {
    latency: stats(r.lat),
    frames: stats(r.frames),
    // intervals over 20 ms: at least one missed vsync at 60 Hz
    longFrames: r.frames.filter((f) => f > 20).length,
  }
}

interface Presentation {
  // keydowns sent, and the Event Timing durations the API reported for them
  nextPaint: { keys: number; reported: number; reportedP50: number | null; reportedP95: number | null; reportedMax: number | null }
  compositor: { drawn: number; dropped: number } | 'UNAVAILABLE'
}

// presentation runs the paced, traced scrub: 60 keys, one every 50 ms.
async function presentation(page: Page): Promise<Presentation> {
  await page.evaluate(() => {
    const w = window as unknown as { __inp: number[]; __keys: number }
    w.__inp = []
    w.__keys = 0
    window.addEventListener('keydown', (e) => (e.target as Element | null)?.closest?.('[data-testid=chronostrip-svg]') && w.__keys++, true)
    new PerformanceObserver((l) => {
      for (const e of l.getEntries() as PerformanceEventTiming[]) if (e.name === 'keydown' && (e.target as Element | null)?.closest?.('[data-testid=chronostrip-svg]')) w.__inp.push(e.duration)
    }).observe({ type: 'event', durationThreshold: 16 } as PerformanceObserverInit)
  })
  const cdp = await page.context().newCDPSession(page)
  const names: string[] = []
  cdp.on('Tracing.dataCollected', (e) => {
    for (const ev of e.value as { name: string }[]) names.push(ev.name)
  })
  const done = new Promise((r) => cdp.once('Tracing.tracingComplete', r))
  await cdp.send('Tracing.start', { categories: 'devtools.timeline,disabled-by-default-devtools.timeline.frame', transferMode: 'ReportEvents' })
  await page.getByTestId('chronostrip-svg').focus()
  for (let i = 0; i < 60; i++) {
    await page.keyboard.press(Math.floor(i / 10) % 2 === 0 ? 'ArrowRight' : 'ArrowLeft')
    await page.waitForTimeout(50)
  }
  await page.waitForTimeout(200)
  await cdp.send('Tracing.end')
  await done
  await cdp.detach()
  const r = await page.evaluate(() => {
    const w = window as unknown as { __inp: number[]; __keys: number }
    return { inp: w.__inp, keys: w.__keys }
  })
  const rep = [...r.inp].sort((a, b) => a - b)
  const at = (q: number) => (rep.length ? rep[Math.min(rep.length - 1, Math.floor(q * rep.length))]! : null)
  const drawn = names.filter((n) => n === 'DrawFrame').length
  const dropped = names.filter((n) => n === 'DroppedFrame').length
  return {
    nextPaint: { keys: r.keys, reported: rep.length, reportedP50: at(0.5), reportedP95: at(0.95), reportedMax: rep.length ? rep[rep.length - 1]! : null },
    compositor: drawn + dropped === 0 ? 'UNAVAILABLE' : { drawn, dropped },
  }
}

const results: Record<string, unknown> = {}

for (const [fixture, server] of [
  ['large-v1', SERVERS.large],
  ['stress-v1', SERVERS.stress],
] as const) {
  test(`scrub latency p95 < 20 ms: ${fixture}`, async ({ page }) => {
    test.setTimeout(180_000)
    const t0 = Date.now()
    await page.goto(`${server}/?view=world&t=300`)
    await expect(page.locator('[data-node]')).toHaveCount(200, { timeout: 30_000 })
    const firstRender = Date.now() - t0
    // the layout's own cost (User Timing from Topology), apart from rendering
    const layoutMs = await page.evaluate(() => {
      const first = new Map<string, number>()
      for (const e of performance.getEntriesByType('measure')) if (e.name.startsWith('odys:layout:') && !first.has(e.name)) first.set(e.name, e.duration)
      return Object.fromEntries(first)
    })
    const layoutTotal = Object.values(layoutMs).reduce((a, b) => a + b, 0)
    const layoutLine = `PERF ${fixture}: layout ${Object.entries(layoutMs)
      .map(([k, v]) => `${k.replace('odys:layout:', '')} ${v.toFixed(1)}`)
      .join(' + ')} = ${layoutTotal.toFixed(1)} ms (first render ${firstRender} ms)`
    console.log(layoutLine)
    test.info().annotations.push({ type: 'perf', description: layoutLine })
    expect(Object.keys(layoutMs).length, 'layout measured').toBeGreaterThan(0)
    expect(layoutTotal, 'layout').toBeLessThan(300)
    // a 200-service graph is beyond dagre's bound: clustered, never dagre
    expect(Object.keys(layoutMs).sort(), 'layout path').toEqual(['odys:layout:cluster', 'odys:layout:place'])
    const out: Record<string, unknown> = { first_render_ms: firstRender, layout_ms: layoutMs }
    for (const view of ['world', 'brain'] as const) {
      if (view === 'brain') {
        await page.goto(`${server}/?view=brain&t=300`)
        await expect(page.getByTestId('matrix')).toBeVisible()
        await expect(page.getByTestId('logs-panel').locator('[role=row]').nth(2)).toBeVisible({ timeout: 20_000 })
      }
      const r = await scrub(page)
      const pres = await presentation(page)
      const comp = pres.compositor
      out[view] = { ...r, ...pres }
      const line =
        `PERF ${fixture} ${view}: scrub input-to-DOM p50 ${r.latency.p50.toFixed(1)} / p95 ${r.latency.p95.toFixed(1)} / p99 ${r.latency.p99.toFixed(1)} ms over ${r.latency.n}; ` +
        `frame interval p50 ${r.frames.p50.toFixed(1)} / p95 ${r.frames.p95.toFixed(1)} / p99 ${r.frames.p99.toFixed(1)} ms over ${r.frames.n} frames, ${r.longFrames} over 20 ms; ` +
        `paced keydown input-to-next-paint: ${pres.nextPaint.reported} of ${pres.nextPaint.keys} keydowns reported (16 ms or more)` +
        `${pres.nextPaint.reported ? `, reported p50 ${pres.nextPaint.reportedP50} / p95 ${pres.nextPaint.reportedP95} / max ${pres.nextPaint.reportedMax} ms` : ''}, the rest not reported by the API; ` +
        `compositor ${comp === 'UNAVAILABLE' ? 'UNAVAILABLE' : `${comp.drawn} drawn, ${comp.dropped} dropped`}`
      console.log(line)
      test.info().annotations.push({ type: 'perf', description: line })
      expect(r.latency.n, `${view}: samples`).toBeGreaterThanOrEqual(170)
      expect(r.latency.p95, `${view}: scrub latency p95`).toBeLessThan(20)
      expect(r.frames.p95, `${view}: frame interval p95`).toBeLessThan(20)
    }
    console.log(`PERF ${fixture}: first render ${firstRender} ms`)
    // the specification's budget, the same for both 200-service fixtures
    expect(firstRender, 'first render').toBeLessThan(3000)
    results[fixture] = out
    const dir = path.dirname(shotDir())
    fs.writeFileSync(path.join(dir, `perf-${fixture}.json`), JSON.stringify(out, null, 1))
    await page.goto(`${server}/?view=world&t=300`)
    await expect(page.locator('[data-node]')).toHaveCount(200, { timeout: 30_000 })
    await page.screenshot({ path: path.join(shotDir(), `g4-${fixture}-world.png`) })
  })
}
