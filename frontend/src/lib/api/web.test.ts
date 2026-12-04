import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// The bridge installs itself on import, so each test gets a fresh module with
// window, fetch and EventSource in place.

type Frame = { name: string; payload: unknown }

class FakeSource {
  static last: FakeSource | null = null
  onmessage: ((e: MessageEvent<string>) => void) | null = null
  close = vi.fn()
  constructor(readonly url: string) {
    FakeSource.last = this
  }

  emit(frame: Frame) {
    this.onmessage?.({ data: JSON.stringify(frame) } as MessageEvent<string>)
  }
}

function lastSource(): FakeSource {
  const s = FakeSource.last
  if (!s) throw new Error('no EventSource was opened')
  return s
}

interface Bridge {
  go: {
    app: {
      App: {
        ListServers: (...args: unknown[]) => Promise<unknown>
        Hello: (...args: unknown[]) => Promise<unknown>
        TransferPickFiles: (...args: unknown[]) => Promise<unknown>
        LockState: (...args: unknown[]) => Promise<unknown>
      }
    }
  }
  runtime: {
    EventsOn: (name: string, fn: (payload: unknown) => void) => unknown
    EventsOnMultiple: (name: string, fn: (payload: unknown) => void, max: number) => unknown
    EventsOff: (name: string) => void
  }
}

const fetchMock = vi.fn()
let bridge: Bridge

async function setUp() {
  vi.resetModules()
  FakeSource.last = null
  fetchMock.mockReset()
  fetchMock.mockResolvedValue(
    new Response(JSON.stringify({ result: 'ok' }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    }),
  )
  vi.stubGlobal('window', { __DAVISH_WEB__: true })
  vi.stubGlobal('location', { replace: vi.fn() })
  vi.stubGlobal('EventSource', FakeSource)
  vi.stubGlobal('fetch', fetchMock)
  await import('./web')
  bridge = vi.mocked(window) as unknown as Bridge
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('browser bridge', () => {
  beforeEach(setUp)

  it('turns a binding into a POST /rpc with its arguments', async () => {
    const list = await bridge.go.app.App.ListServers()
    expect(list).toBe('ok')

    const call = fetchMock.mock.calls[0]
    if (!call) throw new Error('no request was sent')
    expect(call[0]).toBe('/rpc')
    expect(call[1]).toMatchObject({
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ method: 'ListServers', args: [] }),
    })

    await bridge.go.app.App.Hello('sea', 2)
    expect(fetchMock.mock.calls[1]?.[1]).toMatchObject({
      body: JSON.stringify({ method: 'Hello', args: ['sea', 2] }),
    })
  })

  it('rejects with the code errors.ts reads back out of the message', async () => {
    fetchMock.mockResolvedValue(
      new Response(
        JSON.stringify({
          error: { code: 'WEB_UNAVAILABLE', message: 'needs the desktop app' },
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ),
    )

    const err = await bridge.go.app.App.TransferPickFiles('x').catch((e: unknown) => e)
    expect(err).toBeInstanceOf(Error)
    const carried = JSON.parse((err as Error).message) as { code: string }
    expect(carried.code).toBe('WEB_UNAVAILABLE')
  })

  it('sends the browser to the sign-in page when the session is over', async () => {
    fetchMock.mockResolvedValue(new Response('', { status: 401 }))

    await bridge.go.app.App.LockState().catch(() => undefined)
    expect(vi.mocked(location.replace)).toHaveBeenCalledWith('/login')
  })

  it('signs out on the stream frame instead of a failed request', () => {
    bridge.runtime.EventsOn('conn:status', () => undefined)
    const stream = lastSource()

    stream.emit({ name: 'session:end', payload: null })
    expect(stream.close).toHaveBeenCalled()
    expect(vi.mocked(location.replace)).toHaveBeenCalledWith('/login')

    // A listener added afterwards opens a fresh stream.
    bridge.runtime.EventsOn('sysmon:tick', () => undefined)
    expect(lastSource()).not.toBe(stream)
  })

  it('dispatches the event stream to EventsOn listeners', () => {
    const seen: unknown[] = []
    bridge.runtime.EventsOn('conn:status', (payload: unknown) => seen.push(payload))
    const stream = lastSource()
    expect(stream.url).toBe('/events')

    stream.emit({ name: 'conn:status', payload: { state: 'connected' } })
    stream.emit({ name: 'term:data', payload: { id: 't1' } })
    expect(seen).toEqual([{ state: 'connected' }])
  })

  it('stops after EventsOff and after a one-shot listener', () => {
    const seen: unknown[] = []
    const once: unknown[] = []
    bridge.runtime.EventsOn('sysmon:tick', (p: unknown) => seen.push(p))
    bridge.runtime.EventsOnMultiple('sysmon:tick', (p: unknown) => once.push(p), 1)

    lastSource().emit({ name: 'sysmon:tick', payload: 1 })
    expect(once).toHaveLength(1)

    bridge.runtime.EventsOff('sysmon:tick')
    lastSource().emit({ name: 'sysmon:tick', payload: 2 })
    expect(seen).toHaveLength(1)
  })
})
