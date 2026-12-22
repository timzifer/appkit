//go:build darwin

package notify

import (
	"testing"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	u "github.com/timzifer/appkit/internal/unotify"
)

// TestCategory builds categories and actions with every option. It needs no
// bundle: only sending them to the notification center does.
func TestCategory(t *testing.T) {
	if err := u.Bind(); err != nil {
		t.Fatal(err)
	}
	akobjc.WithPool(func() {
		c := category(Category{
			ID: "sign",
			Actions: []Action{
				{ID: "approve", Title: "Approve", Options: AuthenticationRequired, Icon: "checkmark"},
				{ID: "deny", Title: "Deny", Options: Destructive | Foreground},
				{ID: "reply", Title: "Reply", Input: &TextInput{Placeholder: "Label"}},
				{ID: "note", Title: "Note", Icon: "pencil", Input: &TextInput{ButtonTitle: "Save"}},
			},
			Options:                       CustomDismissAction | HiddenPreviewsShowTitle,
			HiddenPreviewsBodyPlaceholder: "A request",
		})
		if got := akobjc.GoString(c.Send(u.SelIdentifier)); got != "sign" {
			t.Errorf("identifier = %q", got)
		}
		if got := objc.Send[uint](c, objc.RegisterName("options")); got != unCategoryOptionCustomDismissAction|unCategoryOptionHiddenPreviewsShowTitle {
			t.Errorf("category options = %#x", got)
		}
		actions := c.Send(objc.RegisterName("actions"))
		if n := objc.Send[uint](actions, u.SelCount); n != 4 {
			t.Fatalf("%d actions, want 4", n)
		}
		deny := actions.Send(u.SelObjectAtIndex, uint(1))
		if got := objc.Send[uint](deny, objc.RegisterName("options")); got != unActionOptionDestructive|unActionOptionForeground {
			t.Errorf("deny options = %#x", got)
		}
		for i, text := range []bool{false, false, true, true} {
			a := actions.Send(u.SelObjectAtIndex, uint(i))
			if got := objc.Send[bool](a, u.SelIsKindOfClass, objc.ID(u.ClsUNTextInputNotificationAction)); got != text {
				t.Errorf("action %d text input = %v, want %v", i, got, text)
			}
		}
		note := actions.Send(u.SelObjectAtIndex, uint(3))
		if got := akobjc.GoString(note.Send(objc.RegisterName("textInputButtonTitle"))); got != "Save" {
			t.Errorf("button title = %q", got)
		}
		if actionIcons() {
			if note.Send(objc.RegisterName("icon")) == 0 {
				t.Error("action icon not set")
			}
		}
	})
}
