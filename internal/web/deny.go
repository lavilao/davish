package web

// denied lists the bindings browser mode answers with WEB_UNAVAILABLE.
//
// Each one needs the computer Davish's window is drawn on: a native file
// chooser, the file manager, Touch ID, or replacing and restarting the
// program. Declared here rather than inside the methods, so the desktop app
// keeps them and one file says what browser mode cannot do.
//
// The reason is an English detail for a bug report; the frontend shows its
// own text for WEB_UNAVAILABLE.
var denied = map[string]string{
	// Wails calls these; a browser must not. Shutdown would close every
	// terminal and connection of every tab.
	"Startup":  "the app's lifecycle is not a call the page makes",
	"Shutdown": "the app's lifecycle is not a call the page makes",

	// A native file chooser, and dropping files from the desktop: the
	// browser has no path to give, only a File it would have to upload.
	"TransferPickFiles":  "choosing files needs the desktop app on that computer",
	"TransferPickFolder": "choosing a folder needs the desktop app on that computer",

	// The file manager of the computer running Davish.
	"TransferReveal": "opening a file manager needs the desktop app on that computer",
	"DiagRevealLog":  "opening the log in a file manager needs the desktop app on that computer",

	"UnlockTouchID": "Touch ID needs the desktop app; use the app's password",

	// Replacing the running program and restarting into it is the
	// desktop's updater: a server restarts with its service manager.
	"UpdateInstall": "updating needs the desktop app on that computer",
	"UpdateRestart": "restarting needs the desktop app on that computer",
	"Relaunch":      "restarting needs the desktop app on that computer",
}
