# Design notes

The concept lives in
[timzifer/systray#5](https://github.com/timzifer/systray/issues/5). This file
records what the implementation decided where the concept left questions
open, and what was measured on the way (macOS 27, Apple silicon).

## Open questions of the concept

1. **Name.** AppKit, `github.com/timzifer/appkit`, macOS only.

2. **Does dequeuing events serve the main queue?** Yes, measured:
   `nextEventMatchingMask:untilDate:distantPast inMode:NSDefaultRunLoopMode
   dequeue:YES` runs the main run loop once, and that serves the main
   dispatch queue (`mainthread/internal/externaltest`, which logs the
   result). `Drain` still runs `CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0,
   true)` until nothing is handled, so it does not depend on that detail.
   `External` is therefore as good as `Owned` for `Do`/`Async`/`After`,
   between two `Drain` calls excepted.

3. **`CefAppProtocol` at run time.** `app.Protocol(name, methods...)` uses
   the runtime's protocol if it exists and declares it otherwise
   (`objc_allocateProtocol`). Both work: the runtime compares protocols by
   name in `conformsToProtocol:`, and a later image (the CEF framework)
   that declares the same protocol is remapped to the registered one.
   *Not yet verified against a real CEF build.*

4. **Go version.** purego v0.11.3 itself requires `go 1.25`, so appkit does
   too. gomium (`go 1.23.2`) has to move to 1.25 to use it.

5. **purego callback slots.** Fixed, not per menu, item or observer: 1
   dispatch trampoline, 4 for the application subclass (+1 per
   `app.Method` requirement), 7 for the delegate, 1 for Apple Event
   handlers, 1 for notification observers, 3 for menu targets: about 17 of
   purego's 2000 per process.

6. **Foreign delegate.** No proxy around the host's delegate. With a
   foreign delegate the library installs Apple Event handlers for `odoc`,
   `GURL` and `rapp` when `OnOpen`/`OnReopen` are used; `SetDockMenu`
   returns `ErrForeignDelegate`; quit handling is not available (that host
   owns `[NSApp run]` anyway). `OnSendEvent` and late `Require` need the
   library's class and return `ErrIncompatibleApp` otherwise.

7. **Apple Event handlers and `finishLaunching`.** Only relevant with a
   foreign delegate (with the library's delegate, AppKit's own handlers
   deliver to `application:openURLs:`, and the cold-start buffer holds what
   arrives before `OnOpen`). The fallback handlers are installed right away
   if `NSApp` runs, otherwise on `NSApplicationWillFinishLaunchingNotification`,
   after AppKit's own and before the launch's events are dispatched.
   *Cold start under a foreign host not yet measured.*

8. **Secure Enclave without blocks.** `secureenclave.Open` does not call
   `evaluatePolicy:localizedReason:reply:`. It puts an `LAContext` with
   `localizedReason` into the attributes of `SecKeyCreateWithData`
   (`kSecUseAuthenticationContext`); `SecKeyCreateDecryptedData` then shows
   the system dialog and blocks until the person decides. No callback slot,
   no main queue; a cancelled `ctx` sends `invalidate` to the context, which
   ends the pending call with `LAErrorAppCancel`. The wrapped key is the
   `toid` attribute of the key (as in timzifer/yardpass's spike), not
   `SecKeyCopyExternalRepresentation`. The access control of a key is read
   from the description of its `SecAccessControl` (there is no public
   accessor): operations and constraints sorted, the finger hashes of
   `pbioc`/`pbioh` dropped, then compared with the description of a new
   one with the same flags. On top, the key must refuse to decrypt with an
   `LAContext` whose `interactionNotAllowed` is set.

9. **Keychain: login keychain, Objective-C dictionaries.** `keychain` uses
   `SecItemAdd`/`SecItemCopyMatching`/`SecItemUpdate`/`SecItemDelete` on
   generic passwords without `kSecUseDataProtectionKeychain`: the data
   protection keychain needs a keychain access group and so a team ID. The
   login keychain's default access list trusts the creating program's code
   signature, which is enough for items the same program reads back; an ad
   hoc signature changes with every build, so a rebuilt program asks once
   more. Queries are `NSMutableDictionary` values (toll-free bridged to
   `CFDictionary`) from the package's `symbols.txt`, as in `secureenclave`;
   the C functions and `kSec*` constants are resolved by hand, and the
   package does not load AppKit. Measured: `SecItemUpdate` with empty
   `kSecValueData` returns `errSecSuccess` but keeps the old data, so `Set`
   deletes and adds the item for an empty secret.

10. **Peers by audit token.** `peer` reads `LOCAL_PEERTOKEN` with
    `getsockopt` from libSystem (purego, no cgo), after `getsockname` has
    shown an `AF_UNIX` socket: `SOL_LOCAL` is 0, which on other sockets is
    `IPPROTO_IP`, where option 6 means something else. The token's eight
    words are decoded in libbsm's order (auid, euid, egid, ruid, rgid, pid,
    asid, pid version). `Running` compares the PID version with
    `proc_pidinfo(PROC_PIDUNIQIDENTIFIERINFO)`, whose
    `proc_uniqidentifierinfo` (56 bytes, `p_idversion` at offset 32) is not
    in the public SDK; a different size is reported as `ErrUnsupported`.
    It answers for processes of other users (launchd) and needs no
    `task_name_for_pid`, which fails for them. purego reports errno as a
    64-bit load of the 32-bit `errno`; only the low half counts.

11. **Code signatures by audit token.** `codesign` looks the guest up with
    `SecCodeCopyGuestWithAttributes` and `kSecGuestAttributeAudit`, so the
    answer is for the execution the token names; a process that exited
    gives OSStatus 100003 (UNIX `ESRCH`), one that exec'd
    `errSecCSNoSuchCode`, both `ErrNoProcess`. Validity is
    `SecCodeCheckValidity` without a requirement; the kind comes from
    requirements evaluated against the chain (`anchor apple` plus
    `kSecCodeInfoPlatformIdentifier` for system binaries, the Mac App Store
    leaf marker `1.2.840.113635.100.6.1.9`, Apple's Developer ID
    requirement, `anchor apple generic`), never from certificate names,
    which only feed the description. Measured: 1-2 ms for the lookup, 2-6
    ms for the first validity check (Chrome), well under 1 ms for each
    requirement after it.

12. **Notifications moved here from systray.** `UNUserNotificationCenter`
    has one delegate per process, which receives every response: a
    process-wide owner like `NSApp` or the run loop. `notify` registers
    its delegate class under a unique name (as `observe.UniqueName` does
    for the other classes) and refuses with `ErrInUse` when the center
    already has a delegate, so a second copy of the library or a host
    toolkit keeps its responses instead of losing them silently. Its
    bindings are in `internal/unotify`, apart from `internal/sym`, so a
    program that never notifies does not load UserNotifications. Without
    a bundle identifier `currentNotificationCenter` raises and kills the
    process, so `New` checks first (`ErrNoBundle`). Completion handlers the
    system passes in are called through `objc.CallBlock`. Measured on macOS
    27: a bundle signed ad hoc with
    `com.apple.developer.usernotifications.time-sensitive` is killed at
    launch (exit 137); without it, `LevelTimeSensitive` is sent without an
    error and delivered as active. systray/notify is a portable facade
    over this package.

13. **Focus status needs a restricted entitlement.** `focus` reads
    `-[INFocusStatusCenter focusStatus].isFocused`. Measured on macOS 27
    with a bundle signed ad hoc: `Authorize` shows the dialog and reports
    authorized, but donotdisturbd drops the connection ("XPC connection
    without Communication Notifications entitlement tried to get Focus
    Status", `DNDErrorDomain` 1004) and `isFocused` reads NO, not nil,
    with a Focus on, in a fresh process as in a long-running one, with
    and without a main run loop. That would look like "no Focus", so
    `Current` asks the process's own signature
    (`SecTaskCopyValueForEntitlement`) for
    `com.apple.developer.usernotifications.communication` first and
    reports `ErrNoEntitlement` without it. Signed ad hoc with that
    entitlement the bundle does not launch at all (launchd spawn error
    163), as with time-sensitive notifications, so it needs a
    provisioning profile. Still open, for want of one: whether
    `isFocused` means any Focus or one that silences this application,
    and how fast a Focus started on another device shows. Also measured:
    `authorizationStatus` reports not determined in each new process
    until `requestAuthorizationWithCompletionHandler:` ran, which then
    answers from the stored decision without a dialog. Without
    `NSFocusStatusUsageDescription` in Info.plist TCC would kill the
    process on the request, so every call checks for it;
    `cmd/bundle -plist KEY=VALUE` adds such strings.

14. **Notification settings.** `notify.Settings` is
    `getNotificationSettingsWithCompletionHandler:`, mapped value for
    value (the Go constants equal Apple's raw values, so a value from a
    later system still shows in `String`). Measured before any
    notification request: authorization not determined, banner style,
    alert, sound and badge "not supported", previews "when
    authenticated".

15. **Several secrets, one approval.** `secureenclave.OpenAll` restores
    every key with the same `LAContext` (`kSecUseAuthenticationContext`)
    and decrypts them one after the other; only the first decryption
    shows the dialog. Measured on macOS 27 with Touch ID: three keys, one
    touch, 2.5-3.8 s in all, the time of the touch; no
    `evaluateAccessControl:` needed. From the second key on the context
    has `interactionNotAllowed` set, so a key the first approval does not
    cover fails instead of asking again, and `check` has already refused
    every key whose access control differs from the one `Seal` gives.
    The context is invalidated when the call returns; a second `OpenAll`
    asks again (measured: it showed a new dialog). Not yet tried: the
    approval by Apple Watch instead of Touch ID.

## Lessons from testing

- **AppKit isa-swizzles `NSApp` for KVO.** `object_getClass(NSApp)` is
  `NSKVONotifying_GoAppKitApplication` once AppKit observes it. Two
  consequences: the application class is taken from `-[NSApp class]`, and
  `sendEvent:` calls super through `objc.SendSuper(id, ownClass, ...)`
  instead of purego's `ID.SendSuper`, which takes the run-time class and
  then recursed endlessly.

- **The reply to `NSTerminateLater` must not go through the main queue.**
  While a quit is on hold AppKit runs a modal loop. If `terminate:` was
  called from inside a main-queue block (`mainthread.Do`), the serial main
  queue never gets to a second block, and the reply never arrives. The reply
  goes through `performSelectorOnMainThread:withObject:waitUntilDone:modes:`
  with the default, modal-panel and event-tracking modes named one by one;
  the common-modes pseudo mode did not fire.

- **`Do` and `Async` share a queue of the library's, not one block of the main
  queue each.** libdispatch serves what the main queue has before events get
  their turn: with a goroutine that calls `Async` without pause and functions of
  0.2 ms, 5 of 6 clicks did not arrive within 1.5 s (macOS 27). One block now
  works for at most 8 ms and queues itself again behind the events. A single
  function that takes longer still holds up everything.
- **`stop:` ends a modal dialog and not the application, if one is open.** One
  `stop:` left `Run` running after its function was back. It is now sent every
  50 ms until `[NSApp run]` has returned, on the same way as the reply to a
  quit: a dialog that was opened from `Do` holds up the main queue.

- **Quitting ends the process.** After `replyToApplicationShouldTerminate:YES`
  AppKit calls `applicationWillTerminate:` and `exit()`. `Run` therefore does
  not return after a quit; the delegate exits with status 1 if `fn`
  returned an error. Replying NO and returning from `Run` instead would
  cancel a logout.

- **A second quit does not ask again.** If `terminate:` arrives while the
  first is on hold, AppKit ends the process at once: no second
  `applicationShouldTerminate:`, measured in Objective-C too. While the handler
  of `app.OnQuit` has not answered, our application class therefore ignores
  `terminate:`. After a yes, while `Run`'s `fn` cleans up, it still works: that
  way a user gets rid of a program that hangs.

- **Touch ID, by hand.** `secureenclave`'s manual test
  (`APPKIT_TEST_TOUCHID=1 go test -run Manual -v ./secureenclave`) passed
  on macOS 27 with Touch ID: a touch returns the secret, Cancel gives
  `ErrCancelled`, and a context that ends closes the dialog
  (`context.DeadlineExceeded`). Changing the enrolled fingers is not yet
  tried.

## Acceptance criteria (concept) and where they stand

| Criterion | State |
|---|---|
| gomium window, systray icon and argos observer in one process, any order | open: needs systray and gomium switched over |
| second `Run`/`ExternalPump` → `ErrLoopOwned`, also from a second copy | done: `mainthread` tests; the second copy is simulated by its marker on `NSApp` |
| Cmd-Q, Dock Quit, logout end `ctx`; the process ends only after `fn` | done for `terminate:` and the quit Apple Event (`app` subprocess test, demo bundle with `osascript ... to quit`); logout itself not tested |
| cold start by file or `myapp://` link reaches `OnOpen` registered after `Install` | done for URLs with the demo bundle; files go through the same delegate method |
| `CGO_ENABLED=0 GOOS=darwin go build` | done for appkit and argos (arm64, amd64); systray follows |

## Testing

`go test ./...` needs a Mac with a logged-in session (window server). Tests
that need the main loop drive it from `TestMain` with `mainthread.Run`;
`External` and `Hosted` have test packages of their own
(`mainthread/internal/externaltest`, `app/internal/hostedtest`), since a
process enters only one mode. The demo bundle covers what needs
LaunchServices:

```sh
./examples/demo/mkbundle.sh /tmp/demo.log
open "appkitdemo://cold"; sleep 2; open "appkitdemo://warm"
build/AppKitDemo.app/Contents/MacOS/AppKitDemo "appkitdemo://second"   # hands over, exits
osascript -e 'tell application id "com.github.timzifer.appkit.demo" to quit'
cat /tmp/demo.log
```
