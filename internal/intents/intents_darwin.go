//go:build darwin

// Package intents is the Intents binding table of package focus: the
// generated classes and selectors (zsymbols_darwin.go) and Bind, which
// loads the framework and verifies the table.
package intents

import "sync"

const (
	foundationPath = "/System/Library/Frameworks/Foundation.framework/Foundation"
	intentsPath    = "/System/Library/Frameworks/Intents.framework/Intents"
)

var (
	bindOnce sync.Once
	bindErr  error
)

// Bind loads Intents, resolves every class and selector of symbols.txt and
// verifies each pair. The first call decides.
func Bind() error {
	bindOnce.Do(func() {
		bindErr = symbols.Resolve("appkit/focus (Intents)", foundationPath, intentsPath)
	})
	return bindErr
}
