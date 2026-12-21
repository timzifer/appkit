//go:build darwin

// Package login registers the application, and launch agents, login items
// and launch daemons shipped inside its bundle, with SMAppService (macOS 13
// and later). It needs an application bundle; the user can switch each
// service off again in System Settings (OpenSystemSettingsLoginItems).
//
// Current, Register and Unregister act on the application itself. For a
// service inside the bundle, build a Service and call its methods:
//
//	agent := login.Agent("com.example.backup.agent.plist")
//	if err := agent.Register(); err != nil { ... }
//
// An agent's plist lives in Contents/Library/LaunchAgents/ and a daemon's
// in Contents/Library/LaunchDaemons/. They name the executable with
// BundleProgram, a path relative to the bundle (Contents/MacOS/agent),
// rather than Program. A login item is a helper application in
// Contents/Library/LoginItems/, named by its bundle identifier. A daemon
// needs the approval of an administrator: Register then reports
// RequiresApproval through Status.
//
// Registrations, like privacy permissions, are tied to the code signature.
// With an ad hoc signed bundle, a rebuild can drop them: Status then reports
// NotFound (also for the application itself) until Register runs again.
package login

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/bundle"
	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

//go:generate go run ../cmd/objcgen

const serviceManagementPath = "/System/Library/Frameworks/ServiceManagement.framework/ServiceManagement"

// Errors.
var (
	ErrUnsupported = errors.New("appkit/login: needs macOS 13 or later")
	ErrNoBundle    = errors.New("appkit/login: not running from an application bundle")
	// ErrNotFound: the bundle does not contain the agent's or daemon's
	// plist, or the plist name is not a file name.
	ErrNotFound = errors.New("appkit/login: service not found in the bundle")
)

// Error is an NSError that SMAppService returned.
type Error struct {
	Domain      string
	Code        int
	Description string
}

func (e *Error) Error() string {
	return fmt.Sprintf("appkit/login: %s (%s %d)", e.Description, e.Domain, e.Code)
}

// Status is SMAppServiceStatus.
type Status int

const (
	NotRegistered    Status = 0
	Enabled          Status = 1
	RequiresApproval Status = 2 // the user has to allow it in System Settings
	NotFound         Status = 3
)

func (s Status) String() string {
	switch s {
	case NotRegistered:
		return "not registered"
	case Enabled:
		return "enabled"
	case RequiresApproval:
		return "requires approval"
	case NotFound:
		return "not found"
	}
	return fmt.Sprintf("Status(%d)", int(s))
}

type kind int

const (
	mainApp kind = iota
	agent
	loginItem
	daemon
)

// Service is one SMAppService: the application itself or a service inside
// its bundle. The zero value is MainApp.
type Service struct {
	kind kind
	name string // plist name or bundle identifier
}

// MainApp is the application itself (mainAppService).
func MainApp() Service { return Service{kind: mainApp} }

// Agent is the launch agent whose plist plistName (a file name such as
// "com.example.agent.plist") is in Contents/Library/LaunchAgents/ of the
// bundle (agentServiceWithPlistName:).
func Agent(plistName string) Service { return Service{kind: agent, name: plistName} }

// LoginItem is the helper application with bundle identifier bundleID in
// Contents/Library/LoginItems/ of the bundle
// (loginItemServiceWithIdentifier:).
func LoginItem(bundleID string) Service { return Service{kind: loginItem, name: bundleID} }

// Daemon is the launch daemon whose plist plistName is in
// Contents/Library/LaunchDaemons/ of the bundle (daemonServiceWithPlistName:).
func Daemon(plistName string) Service { return Service{kind: daemon, name: plistName} }

func (s Service) String() string {
	switch s.kind {
	case agent:
		return "agent " + s.name
	case loginItem:
		return "login item " + s.name
	case daemon:
		return "daemon " + s.name
	}
	return "main app"
}

var (
	bindOnce sync.Once
	bindErr  error
)

func bind() error {
	bindOnce.Do(func() {
		if err := sym.Bind(); err != nil {
			bindErr = err
			return
		}
		if err := symbols.Resolve("appkit/login", serviceManagementPath); err != nil {
			bindErr = fmt.Errorf("%w (%v)", ErrUnsupported, err)
		}
	})
	return bindErr
}

// plistPath returns where the plist of an agent or daemon has to be, or ""
// for other services.
func (s Service) plistPath() string {
	var dir string
	switch s.kind {
	case agent:
		dir = "LaunchAgents"
	case daemon:
		dir = "LaunchDaemons"
	default:
		return ""
	}
	return filepath.Join(bundle.Path(), "Contents", "Library", dir, s.name)
}

// check reports whether the service can be used at all.
func (s Service) check() error {
	if err := bind(); err != nil {
		return err
	}
	switch s.kind {
	case agent, daemon, loginItem:
		if s.name == "" || strings.ContainsRune(s.name, '/') {
			return fmt.Errorf("%w: %s: invalid name", ErrNotFound, s)
		}
	}
	if !bundle.IsBundled() {
		return ErrNoBundle
	}
	return nil
}

// object returns the SMAppService, autoreleased. Inside a pool.
func (s Service) object() objc.ID {
	cls := objc.ID(ClsSMAppService)
	switch s.kind {
	case agent:
		return cls.Send(SelAgentServiceWithPlistName, akobjc.NSString(s.name))
	case loginItem:
		return cls.Send(SelLoginItemServiceWithIdentifier, akobjc.NSString(s.name))
	case daemon:
		return cls.Send(SelDaemonServiceWithPlistName, akobjc.NSString(s.name))
	}
	return cls.Send(SelMainAppService)
}

// Status reports the state of the service. NotFound with an agent or a
// daemon whose plist is missing from the bundle.
func (s Service) Status() (Status, error) {
	if err := s.check(); err != nil {
		return NotFound, err
	}
	var st Status
	akobjc.WithPool(func() { st = Status(objc.Send[int](s.object(), SelStatus)) })
	return st, nil
}

// Register registers the service. For an agent or a daemon whose plist is
// not in the bundle it returns ErrNotFound. A service that needs approval
// registers without an error; Status then reports RequiresApproval.
func (s Service) Register() error {
	if p := s.plistPath(); p != "" && s.check() == nil {
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("%w: %s (%s)", ErrNotFound, s, p)
		}
	}
	return s.call(SelRegisterAndReturnError)
}

// Unregister removes the registration.
func (s Service) Unregister() error { return s.call(SelUnregisterAndReturnError) }

func (s Service) call(sel objc.SEL) error {
	if err := s.check(); err != nil {
		return err
	}
	var err error
	akobjc.WithPool(func() {
		var nsErr objc.ID
		if objc.Send[bool](s.object(), sel, &nsErr) {
			return
		}
		if nsErr == 0 {
			err = errors.New("appkit/login: failed")
			return
		}
		err = &Error{
			Domain:      akobjc.GoString(nsErr.Send(sym.SelDomain)),
			Code:        objc.Send[int](nsErr, sym.SelCode),
			Description: akobjc.GoString(nsErr.Send(sym.SelLocalizedDescription)),
		}
	})
	return err
}

// Current reports whether the application starts at login:
// MainApp().Status().
func Current() (Status, error) { return MainApp().Status() }

// Register adds the application to the login items: MainApp().Register().
func Register() error { return MainApp().Register() }

// Unregister removes it: MainApp().Unregister().
func Unregister() error { return MainApp().Unregister() }

// OpenSystemSettingsLoginItems opens the Login Items pane of System
// Settings, where the user approves a service that RequiresApproval.
func OpenSystemSettingsLoginItems() error {
	if err := bind(); err != nil {
		return err
	}
	objc.ID(ClsSMAppService).Send(SelOpenSystemSettingsLoginItems)
	return nil
}

// StatusForLegacyPlist reports the state of a launchd plist installed
// outside the bundle the old way, such as one in ~/Library/LaunchAgents
// that a bundled agent replaces (statusForLegacyURL:). It needs no bundle.
func StatusForLegacyPlist(path string) (Status, error) {
	if err := bind(); err != nil {
		return NotFound, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return NotFound, err
	}
	var st Status
	akobjc.WithPool(func() {
		url := objc.ID(sym.ClsNSURL).Send(sym.SelFileURLWithPath, akobjc.NSString(abs))
		st = Status(objc.Send[int](objc.ID(ClsSMAppService), SelStatusForLegacyURL, url))
	})
	return st, nil
}
