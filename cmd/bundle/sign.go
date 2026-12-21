package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// signing is how the bundle is signed.
type signing struct {
	identity     string // codesign identity; "-" for ad hoc, "" for none
	entitlements string // entitlements plist for the main executable; "" for none
	profile      string // provisioning profile to embed; "" for none
	hardened     bool   // --options runtime
}

// adHoc is the codesign identity of an ad hoc signature.
const adHoc = "-"

// signIdentity turns the value of -sign into a codesign identity: the
// former boolean -sign=true and -sign=false still work.
func signIdentity(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "false", "0", "no", "none":
		return ""
	case "true", "1", "yes":
		return adHoc
	}
	return v
}

// signPlan is a checked signing, ready to run once the bundle is written.
type signPlan struct {
	signing
	entitlementsData []byte // what goes to codesign --entitlements; nil for none
}

// restricted reports whether an entitlement needs a provisioning profile:
// AMFI kills a program at launch whose signature claims one the profile
// does not grant (measured with com.apple.developer.usernotifications.time-sensitive,
// signed ad hoc: SIGKILL).
func restricted(key string) bool {
	return strings.HasPrefix(key, "com.apple.developer.") || key == "com.apple.application-identifier"
}

const (
	appIDKey  = "com.apple.application-identifier"
	teamIDKey = "com.apple.developer.team-identifier"
)

// planSigning checks s for the bundle id before anything is written: a
// bundle that macOS kills at launch is worse than an error now.
func planSigning(s signing, id string) (*signPlan, error) {
	p := &signPlan{signing: s}
	if s.identity == "" {
		if s.entitlements != "" || s.profile != "" || s.hardened {
			return nil, errors.New("-entitlements, -profile and -hardened need a signature; drop -sign=false")
		}
		return p, nil
	}

	var ents map[string]any
	binaryEnts := false
	if s.entitlements != "" {
		data, err := os.ReadFile(s.entitlements)
		if err != nil {
			return nil, err
		}
		p.entitlementsData = data
		if bytes.HasPrefix(data, []byte("bplist")) {
			binaryEnts = true
			fmt.Fprintf(os.Stderr, "bundle: warning: entitlements %s are a binary plist; not checked\n", s.entitlements)
		} else if ents, err = plistDict(data); err != nil {
			return nil, fmt.Errorf("entitlements %s: %w", s.entitlements, err)
		}
	}
	var needProfile []string
	for k := range ents {
		if restricted(k) {
			needProfile = append(needProfile, k)
		}
	}
	slices.Sort(needProfile)

	if s.profile == "" {
		if len(needProfile) > 0 {
			return nil, fmt.Errorf("entitlements %s need a provisioning profile (-profile); without one macOS kills the program at launch", strings.Join(needProfile, ", "))
		}
		return p, nil
	}
	if s.identity == adHoc {
		return nil, errors.New("-profile needs a signing identity (-sign \"Apple Development: ...\" or \"Developer ID Application: ...\"): a profile names certificates, an ad hoc signature has none")
	}
	prof, err := readProfile(s.profile)
	if err != nil {
		return nil, err
	}
	if !prof.expires.IsZero() && time.Now().After(prof.expires) {
		return nil, fmt.Errorf("profile %s (%s) expired on %s", s.profile, prof.name, prof.expires.Format(time.DateOnly))
	}
	if !matchAppID(prof.appID, prof.team+"."+id) {
		return nil, fmt.Errorf("profile %s (%s) is for %s, not %s.%s", s.profile, prof.name, prof.appID, prof.team, id)
	}
	for _, k := range needProfile {
		if k == appIDKey || k == teamIDKey {
			continue
		}
		if _, ok := prof.entitlements[k]; !ok {
			return nil, fmt.Errorf("profile %s (%s) does not grant %s; macOS would kill the program at launch", s.profile, prof.name, k)
		}
	}
	if binaryEnts {
		return p, nil
	}
	// Like Xcode: a signature backed by a profile names its application and
	// team, which the kernel matches against the profile.
	add := map[string]string{}
	if v, ok := ents[appIDKey]; !ok {
		add[appIDKey] = prof.team + "." + id
	} else if str, _ := v.(string); str != prof.team+"."+id {
		return nil, fmt.Errorf("entitlements: %s is %v, want %s.%s", appIDKey, v, prof.team, id)
	}
	if v, ok := ents[teamIDKey]; !ok {
		add[teamIDKey] = prof.team
	} else if v != prof.team {
		return nil, fmt.Errorf("entitlements: %s is %v, want %s", teamIDKey, v, prof.team)
	}
	if p.entitlementsData == nil {
		p.entitlementsData = []byte(xml.Header + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n<plist version=\"1.0\">\n<dict>\n</dict>\n</plist>\n")
	}
	if p.entitlementsData, err = addStrings(p.entitlementsData, add); err != nil {
		return nil, fmt.Errorf("entitlements: %w", err)
	}
	return p, nil
}

// matchAppID reports whether the application identifier of a profile,
// which may end in a wildcard (TEAM.*, TEAM.dev.example.*), covers want.
func matchAppID(pattern, want string) bool {
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(want, prefix)
	}
	return pattern == want
}

// sign signs the bundle at out: nested executables first (codesign refuses
// a bundle whose extra executables are unsigned), then the bundle with the
// entitlements. The profile is in the bundle already.
func (p *signPlan) sign(out string, nested []string) error {
	if p.identity == "" {
		fmt.Fprintln(os.Stderr, "bundle: not signed; on macOS run: codesign --force -s -", out)
		return nil
	}
	base := []string{"--force", "--sign", p.identity}
	if p.hardened {
		base = append(base, "--options", "runtime")
	}
	for _, e := range nested {
		if err := runTool("codesign", append(slices.Clone(base), e)...); err != nil {
			return err
		}
	}
	args := slices.Clone(base)
	if p.entitlementsData != nil {
		f, err := os.CreateTemp("", "bundle-*.entitlements")
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(f.Name()) }()
		if _, err := f.Write(p.entitlementsData); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		args = append(args, "--entitlements", f.Name())
	}
	return runTool("codesign", append(args, out)...)
}

// embedProfile copies the profile into the bundle, where macOS looks for it.
func (p *signPlan) embedProfile(out string) error {
	if p.profile == "" {
		return nil
	}
	return copyFile(p.profile, filepath.Join(out, "Contents", "embedded.provisionprofile"), 0o644)
}

// profile is what bundle needs of a provisioning profile.
type profile struct {
	name         string
	team         string // the first TeamIdentifier
	appID        string // the application identifier it is for, maybe with a wildcard
	entitlements map[string]any
	expires      time.Time
}

// readProfile reads a provisioning profile: a CMS message whose content is
// an XML property list, stored as is. The signature is not checked here;
// macOS does that at launch.
func readProfile(path string) (*profile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	start := bytes.Index(data, []byte("<?xml"))
	end := bytes.LastIndex(data, []byte("</plist>"))
	if start < 0 || end < start {
		return nil, fmt.Errorf("profile %s: no property list inside; want a .provisionprofile from the developer portal or Xcode", path)
	}
	d, err := plistDict(data[start : end+len("</plist>")])
	if err != nil {
		return nil, fmt.Errorf("profile %s: %w", path, err)
	}
	p := &profile{}
	p.name, _ = d["Name"].(string)
	if teams, _ := d["TeamIdentifier"].([]any); len(teams) > 0 {
		p.team, _ = teams[0].(string)
	}
	p.entitlements, _ = d["Entitlements"].(map[string]any)
	if p.appID, _ = p.entitlements[appIDKey].(string); p.appID == "" {
		p.appID, _ = p.entitlements["application-identifier"].(string)
	}
	if t, _ := p.entitlements[teamIDKey].(string); p.team == "" {
		p.team = t
	}
	if p.team == "" || p.appID == "" {
		return nil, fmt.Errorf("profile %s: no team or application identifier", path)
	}
	if s, _ := d["ExpirationDate"].(string); s != "" {
		if p.expires, err = time.Parse(time.RFC3339, s); err != nil {
			return nil, fmt.Errorf("profile %s: ExpirationDate %q: %w", path, s, err)
		}
	}
	return p, nil
}

// plistDict parses an XML property list whose top level is a dictionary.
// Values are map[string]any, []any, bool, or the text of every other
// element (string, integer, real, date, data).
func plistDict(data []byte) (map[string]any, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = false // the DOCTYPE
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return nil, errors.New("not an XML property list: no <dict>")
		}
		if err != nil {
			return nil, fmt.Errorf("not an XML property list: %w", err)
		}
		if t, ok := tok.(xml.StartElement); ok && t.Name.Local != "plist" {
			if t.Name.Local != "dict" {
				return nil, fmt.Errorf("not a dictionary but <%s>", t.Name.Local)
			}
			v, err := plistValue(d, t)
			if err != nil {
				return nil, fmt.Errorf("not an XML property list: %w", err)
			}
			return v.(map[string]any), nil
		}
	}
}

// plistValue decodes the element start opened.
func plistValue(d *xml.Decoder, start xml.StartElement) (any, error) {
	switch start.Name.Local {
	case "true", "false":
		if err := d.Skip(); err != nil {
			return nil, err
		}
		return start.Name.Local == "true", nil
	case "dict", "array":
		dict, arr := map[string]any{}, []any{}
		key, haveKey := "", false
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.EndElement:
				if start.Name.Local == "dict" {
					return dict, nil
				}
				return arr, nil
			case xml.StartElement:
				if start.Name.Local == "dict" && t.Name.Local == "key" {
					if err := d.DecodeElement(&key, &t); err != nil {
						return nil, err
					}
					haveKey = true
					continue
				}
				v, err := plistValue(d, t)
				if err != nil {
					return nil, err
				}
				if start.Name.Local == "array" {
					arr = append(arr, v)
				} else if haveKey {
					dict[key] = v
					haveKey = false
				} else {
					return nil, fmt.Errorf("<%s> without a <key>", t.Name.Local)
				}
			}
		}
	}
	var text string
	if err := d.DecodeElement(&text, &start); err != nil {
		return nil, err
	}
	return strings.TrimSpace(text), nil
}

// addStrings inserts string entries at the start of the top-level
// dictionary of an XML property list, leaving the rest as it is.
func addStrings(data []byte, add map[string]string) ([]byte, error) {
	if len(add) == 0 {
		return data, nil
	}
	keys := make([]string, 0, len(add))
	for k := range add {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var ins bytes.Buffer
	ins.WriteString("\n")
	for _, k := range keys {
		ins.WriteString("\t<key>")
		_ = xml.EscapeText(&ins, []byte(k))
		ins.WriteString("</key>\n\t<string>")
		_ = xml.EscapeText(&ins, []byte(add[k]))
		ins.WriteString("</string>\n")
	}

	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = false
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, errors.New("no top-level <dict>")
		}
		t, ok := tok.(xml.StartElement)
		if !ok || t.Name.Local != "dict" {
			continue
		}
		off := int(d.InputOffset()) // just after <dict> or <dict/>
		if bytes.HasSuffix(bytes.TrimRight(data[:off], " \t\r\n"), []byte("/>")) {
			// <dict/>: write it out.
			open := bytes.LastIndex(data[:off], []byte("<dict"))
			return slices.Concat(data[:open], []byte("<dict>"), ins.Bytes(), []byte("</dict>"), data[off:]), nil
		}
		return slices.Concat(data[:off], ins.Bytes(), data[off:]), nil
	}
}
