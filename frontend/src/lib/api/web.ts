// The browser's half of the Wails runtime, installed when the page is served
// by browser mode (`davish serve`, internal/web).
//
// The app is written against two globals a Wails webview provides: window.go
// (the bound Go methods) and window.runtime (events, window, clipboard). The
// browser is served the same frontend, so this file gives it the same two
// globals over HTTP — a POST /rpc per call, one SSE stream for every event —
// and nothing else in the app has to know where it runs. hasRuntime
// (lib/api/runtime.ts) turns true once window.runtime is there.
//
// Imported first in main.ts, because modules read hasRuntime as they load.

interface Frame {
  name: string
  payload: unknown
}

interface Listener {
  fn: (payload: unknown) => void
  /** Calls left; -1 for as many as arrive. */
  left: number
}

const listeners = new Map<string, Listener[]>()
let stream: EventSource | null = null

function dispatch(frame: Frame) {
  const list = listeners.get(frame.name)
  if (!list) return
  for (const l of [...list]) {
    l.fn(frame.payload)
    if (l.left > 0) {
      l.left -= 1
      if (l.left === 0) remove(frame.name, l)
    }
  }
}

function remove(name: string, l: Listener) {
  const list = listeners.get(name)
  if (!list) return
  const i = list.indexOf(l)
  if (i >= 0) list.splice(i, 1)
  if (list.length === 0) listeners.delete(name)
}

/** Opens the event stream on the first listener; it reconnects by itself. */
function connect() {
  if (stream) return
  stream = new EventSource('/events')
  stream.onmessage = (e: MessageEvent<string>) => {
    let frame: Frame
    try {
      frame = JSON.parse(e.data) as Frame
    } catch {
      // A frame that cannot be read is dropped, as a lost event is.
      return
    }
    // The stream ends with this frame instead of a 401 when the session is
    // over: a failed request is an error in the browser's console.
    if (frame.name === 'session:end') {
      stream?.close()
      stream = null
      location.replace('/login')
      return
    }
    dispatch(frame)
  }
}

/** One bound Go method. */
async function rpc(method: string, args: unknown[]): Promise<unknown> {
  const res = await fetch('/rpc', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ method, args }),
    credentials: 'same-origin',
  })
  if (res.status === 401) {
    // The session is over: Davish restarted, or 12 hours passed.
    location.replace('/login')
    throw new Error('signed out')
  }
  const body = (await res.json().catch(() => ({}))) as {
    result?: unknown
    error?: { code: string; message: string }
  }
  if (body.error) {
    // errors.ts reads the code back out of the thrown Error's message.
    throw new Error(JSON.stringify(body.error))
  }
  return body.result
}

/**
 * window.go.app.App, built on the fly: the generated bindings
 * (wailsjs/go/app/App) look the name up when they are called, so one proxy
 * covers every method without a list to keep in sync.
 */
function bindings(): Record<string, (...args: unknown[]) => Promise<unknown>> {
  const known = new Map<string, (...args: unknown[]) => Promise<unknown>>()
  return new Proxy(
    {},
    {
      get: (_target, name) => {
        if (typeof name !== 'string') return undefined
        let fn = known.get(name)
        if (!fn) {
          fn = (...args: unknown[]) => rpc(name, args)
          known.set(name, fn)
        }
        return fn
      },
    },
  )
}

/** Ends the session and returns to the sign-in page: what Quit means here. */
async function quit() {
  try {
    await fetch('/logout', { method: 'POST', credentials: 'same-origin' })
  } catch {
    // The page goes either way; the server forgets the session on restart.
  }
  location.replace('/login')
}

const noop = () => {}

const runtime = {
  // Events: the stream carries what Go emits (internal/events).
  EventsOnMultiple(name: string, fn: (payload: unknown) => void, max: number) {
    connect()
    const l: Listener = { fn, left: max }
    const list = listeners.get(name)
    if (list) list.push(l)
    else listeners.set(name, [l])
    return () => remove(name, l)
  },
  EventsOn(name: string, fn: (payload: unknown) => void) {
    return runtime.EventsOnMultiple(name, fn, -1)
  },
  EventsOff(name: string, ...more: string[]) {
    for (const n of [name, ...more]) listeners.delete(n)
  },
  EventsOffAll() {
    listeners.clear()
  },
  // Nothing in Go listens for events from the page; this reaches the other
  // tabs, like the Wails runtime would reach the window.
  EventsEmit(name: string, ...args: unknown[]) {
    void fetch('/emit', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name, args }),
      credentials: 'same-origin',
    })
  },

  // The window is the browser tab.
  WindowMinimise: noop,
  WindowUnminimise: noop,
  WindowMaximise: noop,
  WindowUnmaximise: noop,
  WindowToggleMaximise: noop,
  WindowFullscreen: noop,
  WindowUnfullscreen: noop,
  WindowCenter: noop,
  WindowSetAlwaysOnTop: noop,
  WindowSetPosition: noop,
  WindowSetSize: noop,
  WindowSetMinSize: noop,
  WindowSetMaxSize: noop,
  WindowSetBackgroundColour: noop,
  WindowSetLightTheme: noop,
  WindowSetDarkTheme: noop,
  WindowSetSystemDefaultTheme: noop,
  WindowIsMaximised: () => false,
  WindowIsMinimised: () => false,
  WindowIsFullscreen: () => false,
  WindowIsNormal: () => true,
  WindowGetSize: () => ({ w: window.innerWidth, h: window.innerHeight }),
  WindowGetPosition: () => ({ x: 0, y: 0 }),
  WindowSetTitle: (title: string) => {
    document.title = title
  },
  WindowReload: () => location.reload(),
  WindowReloadApp: () => location.reload(),

  // Opening a link, the clipboard and the log all have browser equivalents.
  BrowserOpenURL: (url: string) => {
    window.open(url, '_blank', 'noopener,noreferrer')
  },
  ClipboardGetText: () => navigator.clipboard.readText(),
  ClipboardSetText: (text: string) => navigator.clipboard.writeText(text),

  // Dropping files from the desktop has no path to give here: uploads from
  // this computer need the desktop app (internal/web/deny.go).
  OnFileDrop: noop,
  OnFileDropOff: noop,
  CanResolveFilePaths: () => false,
  ResolveFilePaths: () => [],

  LogPrint: (...args: unknown[]) => console.log(...args),
  LogTrace: (...args: unknown[]) => console.debug(...args),
  LogDebug: (...args: unknown[]) => console.debug(...args),
  LogInfo: (...args: unknown[]) => console.info(...args),
  LogWarning: (...args: unknown[]) => console.warn(...args),
  LogError: (...args: unknown[]) => console.error(...args),
  LogFatal: (...args: unknown[]) => console.error(...args),

  Environment: () => ({ OS: 'web', Arch: 'web', BuildType: 'web' }),
  ScreenGetAll: () => [],
  Quit: () => void quit(),
  Hide: noop,
  Show: noop,
}

// What browser mode's inline stand-in (internal/web/boot.go) collected
// before this loaded.
interface Pending {
  calls: {
    name: string
    args: unknown[]
    resolve: (v: unknown) => void
    reject: (e: unknown) => void
  }[]
  listeners: { name: string; fn: (payload: unknown) => void; max: number; canceled: boolean }[]
}

// Exported so the file is a module: it is imported for this side effect.
export function installWebBridge() {
  const w = window as unknown as Record<string, unknown>
  // lib/api/runtime.ts imports this too, so installing twice must do nothing.
  if (w.__davishBridge) return
  w.__davishBridge = true
  w.go = { app: { App: bindings() } }
  w.runtime = runtime

  // Calls and listeners the page made before the app's bundle loaded belong
  // to this bridge: they answer now, in the order they came.
  const pending = w.__davishPending as Pending | undefined
  delete w.__davishPending
  if (!pending) return
  for (const l of pending.listeners) {
    if (!l.canceled) runtime.EventsOnMultiple(l.name, l.fn, l.max)
  }
  for (const c of pending.calls) {
    rpc(c.name, c.args).then(c.resolve, c.reject)
  }
}

// The flag comes from index.html, which browser mode rewrites on the way out
// (internal/web/server.go); the desktop build keeps its own page and stays on
// the Wails runtime.
if (typeof window !== 'undefined' && window.__DAVISH_WEB__) installWebBridge()
