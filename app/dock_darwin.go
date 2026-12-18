//go:build darwin

package app

import (
	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/image"
	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/dispatch"
	"github.com/timzifer/appkit/internal/sym"
)

// DockTile is the application's tile in the Dock (NSDockTile). It is only
// visible with PolicyRegular.
type DockTile struct{}

// Dock returns the application's Dock tile.
func Dock() DockTile { return DockTile{} }

// SetBadge shows s on the tile; "" removes the badge.
func (DockTile) SetBadge(s string) error {
	a, err := installed()
	if err != nil {
		return err
	}
	dispatch.Do(func() {
		var label objc.ID
		if s != "" {
			label = akobjc.NSString(s)
		}
		tile := a.Send(sym.SelDockTile)
		tile.Send(sym.SelSetBadgeLabel, label)
		tile.Send(sym.SelDisplay)
	})
	return nil
}

// SetIcon replaces the application icon in the Dock (and in alerts) while
// the process runs; the zero Image restores the bundle's icon.
func (DockTile) SetIcon(img image.Image) error {
	a, err := installed()
	if err != nil {
		return err
	}
	dispatch.Do(func() {
		ns := img.NSImage(0)
		a.Send(sym.SelSetApplicationIconImage, ns)
		akobjc.Release(ns)
	})
	return nil
}

// NSRequestUserAttentionType.
const (
	criticalRequest      = 0
	informationalRequest = 10
)

// RequestAttention bounces the Dock icon while the application is not
// active: once, or until it is activated when critical is set. cancel stops
// it early.
func (DockTile) RequestAttention(critical bool) (cancel func(), err error) {
	a, err := installed()
	if err != nil {
		return nil, err
	}
	kind := informationalRequest
	if critical {
		kind = criticalRequest
	}
	var id int
	dispatch.Do(func() { id = objc.Send[int](a, sym.SelRequestUserAttention, kind) })
	return func() {
		dispatch.Do(func() { a.Send(sym.SelCancelUserAttentionRequest, id) })
	}, nil
}
