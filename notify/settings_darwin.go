//go:build darwin

package notify

import (
	"context"
	"fmt"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	u "github.com/timzifer/appkit/internal/unotify"
)

// Settings are the user's notification settings for this application, as
// System Settings → Notifications shows them.
//
// The user can change them at any time, also while the application runs,
// and macOS does not report a change: read them again where they matter,
// such as before an important notification or when the application becomes
// active.
type Settings struct {
	// Authorization is the user's decision on notifications. It follows
	// the "Allow notifications" switch, so it reports AuthorizationDenied
	// when the user turned notifications off after allowing them, while
	// Authorize only asks once.
	Authorization Authorization
	// AlertStyle is how a notification shows: a banner that goes away by
	// itself, with its actions behind "Options", or an alert that stays,
	// with its actions as buttons.
	AlertStyle AlertStyle
	// Alert: banners and alerts show at all.
	Alert Setting
	// Sound: notifications play their sound.
	Sound Setting
	// Badge: the application icon shows a badge.
	Badge Setting
	// LockScreen: notifications show on the lock screen.
	LockScreen Setting
	// NotificationCenter: notifications stay in Notification Center.
	NotificationCenter Setting
	// TimeSensitive: LevelTimeSensitive notifications break through a
	// Focus. SettingNotSupported unless the application's signature has
	// the time-sensitive entitlement (see Level).
	TimeSensitive Setting
	// ScheduledDelivery: notifications are held back for the scheduled
	// summary instead of showing right away. Not reported for every
	// application; SettingNotSupported then.
	ScheduledDelivery Setting
	// ShowPreviews is when a notification shows its body.
	ShowPreviews ShowPreviews
}

// Authorization is UNAuthorizationStatus.
type Authorization int

const (
	// AuthorizationNotDetermined: the user was not asked yet (Authorize
	// asks).
	AuthorizationNotDetermined Authorization = 0
	// AuthorizationDenied: notifications are off for the application.
	AuthorizationDenied Authorization = 1
	// AuthorizationAuthorized: the user allowed notifications.
	AuthorizationAuthorized Authorization = 2
	// AuthorizationProvisional: notifications go quietly to Notification
	// Center until the user decides.
	AuthorizationProvisional Authorization = 3
)

func (a Authorization) String() string {
	switch a {
	case AuthorizationNotDetermined:
		return "not determined"
	case AuthorizationDenied:
		return "denied"
	case AuthorizationAuthorized:
		return "authorized"
	case AuthorizationProvisional:
		return "provisional"
	}
	return fmt.Sprintf("Authorization(%d)", int(a))
}

// AlertStyle is UNAlertStyle.
type AlertStyle int

const (
	// AlertStyleNone: no banner or alert, only Notification Center.
	AlertStyleNone AlertStyle = 0
	// AlertStyleBanner: a banner that goes away by itself; actions hide
	// behind "Options". The default.
	AlertStyleBanner AlertStyle = 1
	// AlertStyleAlert: an alert that stays until the user handles it,
	// with its actions as buttons.
	AlertStyleAlert AlertStyle = 2
)

func (s AlertStyle) String() string {
	switch s {
	case AlertStyleNone:
		return "none"
	case AlertStyleBanner:
		return "banner"
	case AlertStyleAlert:
		return "alert"
	}
	return fmt.Sprintf("AlertStyle(%d)", int(s))
}

// Setting is UNNotificationSetting: one switch of the settings.
type Setting int

const (
	// SettingNotSupported: the switch does not apply to the application.
	SettingNotSupported Setting = 0
	// SettingDisabled: the user turned it off.
	SettingDisabled Setting = 1
	// SettingEnabled: it is on.
	SettingEnabled Setting = 2
)

func (s Setting) String() string {
	switch s {
	case SettingNotSupported:
		return "not supported"
	case SettingDisabled:
		return "disabled"
	case SettingEnabled:
		return "enabled"
	}
	return fmt.Sprintf("Setting(%d)", int(s))
}

// ShowPreviews is UNShowPreviewsSetting: when a notification shows its body
// (see Category.HiddenPreviewsBodyPlaceholder).
type ShowPreviews int

const (
	// PreviewsAlways shows the body always.
	PreviewsAlways ShowPreviews = 0
	// PreviewsWhenAuthenticated shows it when the Mac is unlocked.
	PreviewsWhenAuthenticated ShowPreviews = 1
	// PreviewsNever never shows it.
	PreviewsNever ShowPreviews = 2
)

func (s ShowPreviews) String() string {
	switch s {
	case PreviewsAlways:
		return "always"
	case PreviewsWhenAuthenticated:
		return "when authenticated"
	case PreviewsNever:
		return "never"
	}
	return fmt.Sprintf("ShowPreviews(%d)", int(s))
}

// Settings reads the user's notification settings for this application. It
// does not ask for anything.
func (n *Notifier) Settings(ctx context.Context) (Settings, error) {
	if err := n.check(); err != nil {
		return Settings{}, err
	}
	return n.p.settings(ctx)
}

func (p *platformNotifier) settings(ctx context.Context) (Settings, error) {
	done := make(chan Settings, 1)
	block := objc.NewBlock(func(_ objc.Block, s objc.ID) {
		get := func(sel objc.SEL) int { return objc.Send[int](s, sel) }
		done <- Settings{
			Authorization:      Authorization(get(u.SelAuthorizationStatus)),
			AlertStyle:         AlertStyle(get(u.SelAlertStyle)),
			Alert:              Setting(get(u.SelAlertSetting)),
			Sound:              Setting(get(u.SelSoundSetting)),
			Badge:              Setting(get(u.SelBadgeSetting)),
			LockScreen:         Setting(get(u.SelLockScreenSetting)),
			NotificationCenter: Setting(get(u.SelNotificationCenterSetting)),
			TimeSensitive:      Setting(get(u.SelTimeSensitiveSetting)),
			ScheduledDelivery:  Setting(get(u.SelScheduledDeliverySetting)),
			ShowPreviews:       ShowPreviews(get(u.SelShowPreviewsSetting)),
		}
	})
	akobjc.WithPool(func() {
		p.center.Send(u.SelGetNotificationSettingsWithCompletionHandler, block)
	})
	block.Release()
	select {
	case s := <-done:
		return s, nil
	case <-ctx.Done():
		return Settings{}, ctx.Err()
	}
}
