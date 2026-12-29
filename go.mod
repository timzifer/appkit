// Deprecated: appkit continues as three modules. The program itself (NSApp, main loop, menus,
// notifications, bundle) is in github.com/timzifer/go-macapp, keys and code signatures are in
// github.com/timzifer/go-mactrust, and the Objective-C layer is github.com/timzifer/go-objc.
module github.com/timzifer/appkit

go 1.25.0

require github.com/ebitengine/purego v0.11.3

// v0.12.2 was set on a commit older than v0.12.1. Use v0.12.3.
retract v0.12.2
