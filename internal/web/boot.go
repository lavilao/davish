package web

// bootScript goes into index.html before the app's module (server.go).
//
// The app decides at load whether it runs in the app or in the browser
// preview (frontend/src/lib/api/runtime.ts), and the browser preview shows
// sample data. The real bridge is part of the app's own bundle
// (frontend/src/lib/api/web.ts), and the bundler is free to evaluate it
// after the modules that read that decision, so this stands in for it
// beforehand: hasRuntime is true from the first line of the page, and a call
// or a listener made before the real bridge loads waits here instead of
// being lost (installWebBridge in web.ts takes them over).
const bootScript = `<script>
(function () {
  var pending = (window.__davishPending = { calls: [], listeners: [] });
  window.__DAVISH_WEB__ = true;
  function noop() {}
  window.go = { app: { App: new Proxy({}, { get: function (_, name) {
    return function () {
      var args = [].slice.call(arguments);
      return new Promise(function (resolve, reject) {
        pending.calls.push({ name: name, args: args, resolve: resolve, reject: reject });
      });
    };
  } }) } };
  window.runtime = {
    EventsOnMultiple: function (name, fn, max) {
      var l = { name: name, fn: fn, max: max === undefined ? -1 : max, canceled: false };
      pending.listeners.push(l);
      return function () { l.canceled = true; };
    },
    EventsOn: function (name, fn) { return window.runtime.EventsOnMultiple(name, fn, -1); },
    EventsOff: noop,
    EventsOffAll: noop,
    EventsEmit: noop,
    LogPrint: noop,
    LogTrace: noop,
    LogDebug: noop,
    LogInfo: noop,
    LogWarning: noop,
    LogError: noop,
    LogFatal: noop,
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
    WindowHide: noop,
    WindowShow: noop,
    Hide: noop,
    Show: noop,
    OnFileDrop: noop,
    OnFileDropOff: noop,
    CanResolveFilePaths: function () { return false; },
    ResolveFilePaths: function () { return []; },
    ScreenGetAll: function () { return []; },
    WindowIsMaximised: function () { return false; },
    WindowIsMinimised: function () { return false; },
    WindowIsFullscreen: function () { return false; },
    WindowIsNormal: function () { return true; },
    WindowGetSize: function () { return { w: window.innerWidth, h: window.innerHeight }; },
    WindowGetPosition: function () { return { x: 0, y: 0 }; },
    WindowSetTitle: function (title) { document.title = title; },
    WindowReload: function () { location.reload(); },
    WindowReloadApp: function () { location.reload(); },
    BrowserOpenURL: function (url) { window.open(url, '_blank', 'noopener,noreferrer'); },
    ClipboardGetText: function () { return navigator.clipboard.readText(); },
    ClipboardSetText: function (text) { return navigator.clipboard.writeText(text); },
    Quit: function () { location.replace('/login'); }
  };
})();
</script>`
