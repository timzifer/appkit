//go:build darwin

package notify

import (
	"context"
	"errors"
	"testing"
)

func TestSettingsStrings(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{AuthorizationNotDetermined.String(), "not determined"},
		{AuthorizationDenied.String(), "denied"},
		{AuthorizationAuthorized.String(), "authorized"},
		{AuthorizationProvisional.String(), "provisional"},
		{Authorization(7).String(), "Authorization(7)"},
		{AlertStyleNone.String(), "none"},
		{AlertStyleBanner.String(), "banner"},
		{AlertStyleAlert.String(), "alert"},
		{AlertStyle(7).String(), "AlertStyle(7)"},
		{SettingNotSupported.String(), "not supported"},
		{SettingDisabled.String(), "disabled"},
		{SettingEnabled.String(), "enabled"},
		{Setting(7).String(), "Setting(7)"},
		{PreviewsAlways.String(), "always"},
		{PreviewsWhenAuthenticated.String(), "when authenticated"},
		{PreviewsNever.String(), "never"},
		{ShowPreviews(7).String(), "ShowPreviews(7)"},
	} {
		if c.got != c.want {
			t.Errorf("String() = %q, want %q", c.got, c.want)
		}
	}
}

func TestSettingsClosed(t *testing.T) {
	n := &Notifier{closed: true}
	if _, err := n.Settings(context.Background()); !errors.Is(err, ErrClosed) {
		t.Errorf("Settings on a closed Notifier = %v, want ErrClosed", err)
	}
}
