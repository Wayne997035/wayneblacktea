import { describe, expect, it } from 'vitest'
import {
  createEndpointer,
  DEFAULT_THRESHOLD,
  type Endpointer,
  type EndpointEvent,
} from './endpoint'

const LOUD = 0.5
const QUIET = 0
const STEP = 50

/** Feeds `[level, duration]` runs, one sample every 50 ms, and returns the events. */
function play(runs: [number, number][], endpointer: Endpointer = createEndpointer()) {
  const events: { event: EndpointEvent; at: number }[] = []
  let now = 0
  endpointer.push(QUIET, now)
  for (const [level, duration] of runs) {
    for (let done = 0; done < duration; done += STEP) {
      now += STEP
      const event = endpointer.push(level, now)
      if (event !== 'none') events.push({ event, at: now })
    }
  }
  return events
}

const named = (events: { event: EndpointEvent }[], name: EndpointEvent) =>
  events.filter((e) => e.event === name)

describe('endpointer', () => {
  // [F1224-468]
  it('segments', () => {
    // a 200 ms noise is dropped
    const pulse = play([[LOUD, 200], [QUIET, 3000]])
    expect(pulse.map((e) => e.event)).toEqual(['discard'])

    // 1 s of voice then 1.5 s of silence is one segment
    const one = play([[LOUD, 1000], [QUIET, 1500]])
    expect(one).toEqual([
      { event: 'speechStart', at: 300 },
      { event: 'segmentEnd', at: 2500 },
    ])

    // a 1 s pause inside a sentence does not cut it
    const paused = play([[LOUD, 1000], [QUIET, 1000], [LOUD, 1000], [QUIET, 2000]])
    expect(named(paused, 'speechStart')).toHaveLength(1)
    expect(named(paused, 'segmentEnd')).toEqual([{ event: 'segmentEnd', at: 4500 }])

    // 40 s without stopping: cut 30 s after speechStart
    const long = play([[LOUD, 40_000]])
    expect(long.slice(0, 2)).toEqual([
      { event: 'speechStart', at: 300 },
      { event: 'segmentEnd', at: 30_300 },
    ])
    expect(named(long, 'segmentEnd')).toHaveLength(1)

    // short pulses 500 ms apart never add up: three of them, then four
    for (const count of [3, 4]) {
      const runs: [number, number][] = []
      for (let i = 0; i < count; i++) runs.push([LOUD, 100], [QUIET, 500])
      const pulses = play(runs)
      expect(named(pulses, 'speechStart')).toEqual([])
      expect(named(pulses, 'segmentEnd')).toEqual([])
      expect(named(pulses, 'discard')).toHaveLength(count)
    }
  })

  // [F1224-468] 300 ms of voice is the start; 250 ms is not
  it('starts at 300 ms of voice, also when it comes with short gaps', () => {
    expect(named(play([[LOUD, 250], [QUIET, 1000]]), 'speechStart')).toEqual([])
    expect(named(play([[LOUD, 300]]), 'speechStart')).toHaveLength(1)
    expect(named(play([[LOUD, 200], [QUIET, 250], [LOUD, 100]]), 'speechStart')).toHaveLength(1)
  })

  // [F1224-468]
  it('is idle only with no segment and no candidate voice', () => {
    const endpointer = createEndpointer()
    expect(endpointer.idle).toBe(true)
    endpointer.push(QUIET, 0)
    endpointer.push(LOUD, 50)
    expect(endpointer.idle).toBe(false)
    expect(endpointer.push(QUIET, 350)).toBe('discard')
    expect(endpointer.idle).toBe(true)
    play([[LOUD, 500], [QUIET, 1000]], endpointer)
    expect(endpointer.idle).toBe(false)
  })

  // [F1224-468] one loud sample after a stalled timer is not a second of voice
  it('does not count a late sample as a long stretch of voice', () => {
    const endpointer = createEndpointer()
    endpointer.push(QUIET, 0)
    expect(endpointer.push(LOUD, 1000)).toBe('none')
  })

  // [F1224-468]
  it('takes a threshold that can be raised later', () => {
    const level = DEFAULT_THRESHOLD * 2
    expect(named(play([[level, 500]]), 'speechStart')).toHaveLength(1)
    const raised = createEndpointer()
    raised.threshold = level * 2
    expect(play([[level, 500]], raised)).toEqual([])
    expect(play([[level, 500]], createEndpointer({ threshold: level * 2 }))).toEqual([])
  })
})
