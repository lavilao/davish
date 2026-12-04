/// <reference types="svelte" />
/// <reference types="vite/client" />

/** The app version from wails.json, set by vite.config.ts. */
declare const __APP_VERSION__: string

interface Window {
  /** Set by browser mode's index.html (internal/web): run through the browser bridge. */
  __DAVISH_WEB__?: boolean
}
