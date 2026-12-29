# appkit

<p align="center">
  <img src="docs/images/gopher.png" alt="appkit gopher" width="200">
</p>

> **appkit is no longer developed.** It continues as
> [go-macapp](https://github.com/timzifer/go-macapp) (the program itself: `NSApp`, main loop, menus,
> notifications, bundle), [go-mactrust](https://github.com/timzifer/go-mactrust) (`secureenclave`,
> `keychain`, `codesign`, `peer`) and [go-objc](https://github.com/timzifer/go-objc) (`objc`,
> `cmd/objcgen`). `screen` and `appearance` have no successor. This last version has every package and
> keeps working.

appkit manages `NSApp`, the main thread, the main run loop and a few
application-wide services for Go programs on macOS. It is **not** a set of
AppKit bindings: windows, dialogs, the clipboard and the like stay with
whatever toolkit hosts them (for full bindings see
[macdriver](https://github.com/progrium/macdriver)).

It exists because a process has one `NSApp`, one main thread and one main
run loop, and several libraries want them at the same time: a tray icon
([systray](https://github.com/timzifer/systray)), session events
([argos](https://github.com/timzifer/argos)), an embedded browser ([gomium](https://github.com/timzifer/gomium)). appkit is the one place that
creates `NSApp` and decides who drives the loop, so they no longer have to
agree by convention.

- macOS only: every library package is `//go:build darwin` (the tools in
  `cmd/` run anywhere).
- `CGO_ENABLED=0`: everything goes through [purego](https://github.com/ebitengine/purego).
- No `init()` that locks threads or touches AppKit.

> **Status: pre-release.** The API may change until v1.

## One loop

```go
func init() { runtime.LockOSThread() } // Run needs the main thread

func main() {
    ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
    defer stop()
    err := mainthread.Run(ctx, func(ctx context.Context) error {
        // Your program. Tray, browser, observers ...
        <-ctx.Done() // Ctrl-C, or Cmd-Q / Quit in the Dock / logout
        return cleanup()
    })
    ...
}
```

Exactly one party drives the main run loop, and the loop leaves `None` only
once:

| State | Who drives it | How it starts |
|---|---|---|
| `Owned` | `mainthread.Run`: `[NSApp run]` | `Run(ctx, fn)` |
| `Hosted` | a host toolkit's `[NSApp run]` (Fyne, Wails, a Cocoa app) | observed, not claimed |
| `External` | the host's own loop, calling `mainthread.Drain` | `ExternalPump()` |

A second `Run` or `ExternalPump` fails with `ErrLoopOwned` naming the owner,
also when the first claim came from another copy of the library (a `/v2`, a
fork): the claim is recorded on `NSApp` itself, not only in Go. Work reaches
the main thread the same way in every state, through the main dispatch queue:
`Do`, `DoTimeout`, `Async`, `After`.

**Quitting.** Cmd-Q, Quit in the Dock and the quit Apple Event at logout end
`Run`'s context with cause `mainthread.ErrTerminated`; the quit waits
(`NSTerminateLater`) until `fn` has returned, then AppKit ends the process
(status 0, or 1 if `fn` returned an error). Clean up inside `fn`.
To ask first ("Save changes?") and perhaps stay, set `app.OnQuit`.

## One NSApp

```go
// Before anything creates NSApp (gomium, for CEF):
app.Require(app.Protocol("CefAppProtocol", ...))
app.Install(app.Options{Policy: app.PolicyAccessory})
```

`app.Install` is the only call to `sharedApplication` in the process. It
creates `NSApp` from a subclass registered at run time that adopts what
consumers required (the subclass keeps the "inside `sendEvent:`" flag
`CefAppProtocol` asks about), and sets the library's application delegate.
If a host created `NSApp` already, it is checked, never replaced; if the
host has its own delegate, features that need the delegate report
`ErrForeignDelegate` and opened URLs fall back to Apple Event handlers.

## Packages

| Package | What |
|---|---|
| [`mainthread`](mainthread) | `Run`, `ExternalPump`/`Drain`, `Mode`, `Do`/`DoTimeout`/`Async`/`After`, `IsMainThread` |
| [`app`](app) | `Install`, `Current`, `Require`, `OnSendEvent`, `FinishLaunching`, `Activate`, activation policy and `ShowInDock`, main menu (`SetMainMenu`, `InstallDefaultMenu`), `SetDockMenu`, `OnOpen` (with cold-start buffer), `OnReopen`, `OnQuit`, `Dock()` badge, icon and attention |
| [`menu`](menu) | a tree of `menu.Item` values → `NSMenu`; `Update` in place (also while open), `OnWillOpen`/`OnDidClose`; clicks run off the main thread |
| [`image`](image) | PNG or `image.Image` → `NSImage`, template flag, size in points |
| [`screen`](screen) | screens, frames, scale, top-left coordinates, mouse position, change events |
| [`appearance`](appearance) | light/dark, accent color, change events |
| [`bundle`](bundle) | `IsBundled`, identifier, resource and framework paths, Info.plist values |
| [`process`](process) | `PreventAppNap`, `OtherInstance` (activate it, hand it URLs) |
| [`login`](login) | start at login, and launch agents, login items and daemons inside the bundle (`SMAppService`, macOS 13+) |
| [`secureenclave`](secureenclave) | keep a small secret behind Touch ID or the Apple Watch with a Secure Enclave key (`Available`, `Seal`, `Open`, `OpenAll` for several secrets with one approval); no entitlement, no developer account |
| [`keychain`](keychain) | small secrets as generic passwords in the login keychain (`Set`, `Get`, `Delete`), readable without a dialog by the program that stored them, e.g. for background work; no entitlement |
| [`peer`](peer) | the process behind a Unix socket by its audit token (`TokenOf`): PID, PID version, user and group IDs, audit session; `Running` tells whether it is still the same execution |
| [`codesign`](codesign) | the code signature of a running process by audit token (`Of`, `Satisfies`): system binary, App Store, Developer ID, ad hoc or unsigned, identifier, team ID, a short description for UI; no entitlement |
| [`notify`](notify) | user notifications (`UNUserNotificationCenter`): `Authorize`, `Send`/`Remove`/`Delivered`, categories with actions and text input, threads, interruption levels (time sensitive), responses, the user's `Settings` (banner or alert, time sensitive, previews, summary); needs a bundle |
| [`focus`](focus) | whether a Focus is on (`INFocusStatusCenter`, macOS 12+): `Authorize`, `Current`; needs a bundle with `NSFocusStatusUsageDescription` and the Communication Notifications entitlement, so a provisioning profile |
| [`workspace`](workspace) | open URLs and files, reveal in Finder |
| [`objc`](objc) | binding tables, strings, blocks, pools, classes and protocols at run time, associated objects |
| [`cmd/objcgen`](cmd/objcgen) | `symbols.txt` → typed `Cls*`/`Sel*` variables plus a table verified at start-up |
| [`cmd/bundle`](cmd/bundle) | wraps a binary into a minimal `.app` for development, signed ad hoc or with an identity, entitlements and a provisioning profile: icon, LaunchAgents for `login.Agent`, extra Info.plist strings (`-plist`, for usage descriptions) |

Click and change callbacks (`menu`, `app.OnOpen`, `screen.OnChange`, ...) run
on a goroutine of the library's, one at a time, never on the main thread.

## Binding tables for your own messages

Consumers list the messages they send in a `symbols.txt` and generate a
verified table:

```
# symbols.txt: <Class> <+|-><selector>
NSStatusBar +systemStatusBar
NSStatusItem -button
```

```go
//go:generate go run github.com/timzifer/appkit/cmd/objcgen@v0.3.0

err := symbols.Resolve("mylib", "/System/Library/Frameworks/AppKit.framework/AppKit")
objc.ID(ClsNSStatusBar).Send(SelSystemStatusBar)
```

A selector that is not listed has no `Sel*` variable and does not compile; a
selector the system does not answer is reported by `Resolve` instead of
crashing later.

## A bundle for development

Notifications ([`notify`](notify)), login items, `secureenclave` and the icon in Touch ID prompts
only work for a process that runs from an `.app` with a bundle identifier.
[`cmd/bundle`](cmd/bundle) wraps a binary into a minimal one, signs it ad hoc
and registers it with LaunchServices. It runs on any host (no Xcode tools);
off macOS it skips signing and registration.

```sh
go build -o build/mytray ./cmd/mytray
go run github.com/timzifer/appkit/cmd/bundle@latest -id dev.example.tray \
    -o ~/Applications/MyTray.app -icon assets/icon-1024.png build/mytray
~/Applications/MyTray.app/Contents/MacOS/mytray   # stdout stays in the terminal
```

- `-icon` takes an `.icns` file, or a square PNG of at least 512x512
  (1024x1024 for the largest Retina size) that bundle converts itself.
- `-agent PLIST` copies a LaunchAgent into `Contents/Library/LaunchAgents` for
  [`login.Agent`](login) and checks that its `BundleProgram` names an
  executable passed after the main one.
- `-sign IDENTITY` signs with a keychain identity (`Apple Development: …`,
  `Developer ID Application: …`) instead of ad hoc, nested executables
  included; `-sign=false` does not sign. With an identity the hardened
  runtime is on (`-hardened=false` turns it off).
- `-entitlements FILE` signs the main executable with these entitlements.
  Those under `com.apple.developer.` (time-sensitive notifications, iCloud, …)
  need `-profile FILE`, a provisioning profile that bundle embeds as
  `Contents/embedded.provisionprofile`. Without one macOS kills the program
  at launch, so bundle refuses; it also checks that the profile is for the
  bundle identifier, grants the entitlements and has not expired.
- The bundle is an agent (`LSUIElement`): no Dock icon. Keep it out of `/tmp`,
  where macOS may refuse to register it.

```sh
go run github.com/timzifer/appkit/cmd/bundle@latest -id dev.example.notify \
    -o ~/Applications/NotifyDemo.app -sign "Apple Development: Jo Example (ABCDE12345)" \
    -entitlements notify.entitlements -profile NotifyDemo.provisionprofile build/notify-demo
```

It is a development aid, not a packaging tool: no notarization, no disk
images or installers.

## Trying it

```sh
go test ./...                              # needs a Mac with a logged-in session
CGO_ENABLED=0 go run ./examples/demo       # Dock app with menus, badge, quit handling
./examples/demo/mkbundle.sh && open "appkitdemo://hello"   # cold start by URL
```

Design notes and measurements: [docs/design.md](docs/design.md).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report security issues privately, as
described in [SECURITY.md](SECURITY.md).

## License

Apache License 2.0, see [LICENSE](LICENSE).
