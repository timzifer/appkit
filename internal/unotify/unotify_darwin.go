//go:build darwin

// Package unotify is the UserNotifications binding table of package notify:
// the generated classes and selectors (zsymbols_darwin.go) and Bind, which
// loads the framework and verifies the table.
package unotify

import "sync"

const (
	foundationPath        = "/System/Library/Frameworks/Foundation.framework/Foundation"
	userNotificationsPath = "/System/Library/Frameworks/UserNotifications.framework/UserNotifications"
)

var (
	bindOnce sync.Once
	bindErr  error
)

// Bind loads UserNotifications, resolves every class and selector of
// symbols.txt and verifies each pair. The first call decides.
func Bind() error {
	bindOnce.Do(func() {
		bindErr = symbols.Resolve("appkit/notify (UserNotifications)", foundationPath, userNotificationsPath)
	})
	return bindErr
}
