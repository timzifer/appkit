package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const plistHead = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
`

const timeSensitive = "com.apple.developer.usernotifications.time-sensitive"

// writeFile writes content to name in dir and returns its path.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeProfile writes a provisioning profile: the property list between
// bytes that stand for the CMS envelope.
func fakeProfile(t *testing.T, dir, appID string, expires time.Time, grants ...string) string {
	t.Helper()
	var ents strings.Builder
	for _, g := range grants {
		fmt.Fprintf(&ents, "\t\t<key>%s</key>\n\t\t<true/>\n", g)
	}
	body := plistHead + fmt.Sprintf(`<dict>
	<key>Name</key>
	<string>Test Profile</string>
	<key>TeamIdentifier</key>
	<array>
		<string>ABCDE12345</string>
	</array>
	<key>ExpirationDate</key>
	<date>%s</date>
	<key>Entitlements</key>
	<dict>
		<key>com.apple.application-identifier</key>
		<string>%s</string>
		<key>com.apple.developer.team-identifier</key>
		<string>ABCDE12345</string>
		<key>keychain-access-groups</key>
		<array>
			<string>ABCDE12345.*</string>
		</array>
%s	</dict>
</dict>
</plist>
`, expires.UTC().Format(time.RFC3339), appID, ents.String())
	return writeFile(t, dir, "test.provisionprofile", "0\x82\x10\x00\x06\t*\x86H\x86\xf7\r\x01\x07\x02"+body+"\xa0\x82\x0b\x00 signature")
}

func entitlementsFile(t *testing.T, dir string, keys ...string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(plistHead + "<dict>\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "\t<key>%s</key>\n\t<true/>\n", k)
	}
	b.WriteString("</dict>\n</plist>\n")
	return writeFile(t, dir, "app.entitlements", b.String())
}

func TestSignIdentity(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "false": "", "none": "", "true": "-", "-": "-",
		"Developer ID Application: Example Inc. (ABCDE12345)": "Developer ID Application: Example Inc. (ABCDE12345)",
	} {
		if got := signIdentity(in); got != want {
			t.Errorf("signIdentity(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPlanSigningRefuses(t *testing.T) {
	dir := t.TempDir()
	const id = "dev.example.notify"
	const dev = "Apple Development: Jo Example (ABCDE12345)"
	future := time.Now().Add(24 * time.Hour)
	ts := entitlementsFile(t, dir, timeSensitive)
	plain := entitlementsFile(t, t.TempDir(), "com.apple.security.get-task-allow")
	for name, c := range map[string]struct {
		s    signing
		want string
	}{
		"entitlements unsigned": {signing{entitlements: plain}, "need a signature"},
		"restricted ad hoc":     {signing{identity: adHoc, entitlements: ts}, "need a provisioning profile"},
		"restricted identity":   {signing{identity: dev, entitlements: ts}, "need a provisioning profile"},
		"profile ad hoc":        {signing{identity: adHoc, entitlements: ts, profile: fakeProfile(t, t.TempDir(), "ABCDE12345."+id, future, timeSensitive)}, "needs a signing identity"},
		"other app":             {signing{identity: dev, entitlements: ts, profile: fakeProfile(t, t.TempDir(), "ABCDE12345.dev.example.other", future, timeSensitive)}, "is for ABCDE12345.dev.example.other"},
		"not granted":           {signing{identity: dev, entitlements: ts, profile: fakeProfile(t, t.TempDir(), "ABCDE12345."+id, future)}, "does not grant " + timeSensitive},
		"expired":               {signing{identity: dev, entitlements: ts, profile: fakeProfile(t, t.TempDir(), "ABCDE12345."+id, time.Now().Add(-time.Hour), timeSensitive)}, "expired"},
		"no profile inside":     {signing{identity: dev, entitlements: ts, profile: writeFile(t, t.TempDir(), "x.provisionprofile", "garbage")}, "no property list"},
		"wrong app id": {signing{identity: dev, profile: fakeProfile(t, t.TempDir(), "ABCDE12345."+id, future),
			entitlements: writeFile(t, t.TempDir(), "e.entitlements", plistHead+"<dict><key>com.apple.application-identifier</key><string>ABCDE12345.other</string></dict></plist>")}, "want ABCDE12345." + id},
	} {
		if _, err := planSigning(c.s, id); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: planSigning = %v, want error containing %q", name, err, c.want)
		}
	}
	// Entitlements that need no profile are fine ad hoc.
	if _, err := planSigning(signing{identity: adHoc, entitlements: plain}, id); err != nil {
		t.Errorf("ad hoc with get-task-allow: %v", err)
	}
}

func TestPlanSigningAddsIdentifiers(t *testing.T) {
	dir := t.TempDir()
	const id = "dev.example.notify"
	future := time.Now().Add(24 * time.Hour)
	prof := fakeProfile(t, dir, "ABCDE12345.dev.example.*", future, timeSensitive)
	for name, ents := range map[string]string{
		"file":  entitlementsFile(t, t.TempDir(), timeSensitive),
		"empty": writeFile(t, t.TempDir(), "e.entitlements", plistHead+"<dict/>\n</plist>\n"),
		"none":  "",
	} {
		p, err := planSigning(signing{identity: "Apple Development: Jo", entitlements: ents, profile: prof}, id)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := plistDict(p.entitlementsData)
		if err != nil {
			t.Fatalf("%s: merged entitlements do not parse: %v\n%s", name, err, p.entitlementsData)
		}
		if got[appIDKey] != "ABCDE12345."+id || got[teamIDKey] != "ABCDE12345" {
			t.Errorf("%s: identifiers missing: %v", name, got)
		}
		if name == "file" && got[timeSensitive] != true {
			t.Errorf("%s: lost %s: %v", name, timeSensitive, got)
		}
	}
}

func TestPlistDict(t *testing.T) {
	d, err := plistDict([]byte(plistHead + `<dict>
	<key>s</key><string> x </string>
	<key>n</key><integer>3</integer>
	<key>b</key><false/>
	<key>a</key><array><string>1</string><dict><key>k</key><true/></dict></array>
	<key>e</key><dict/>
</dict></plist>`))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := d["a"].([]any)
	if d["s"] != "x" || d["n"] != "3" || d["b"] != false || len(a) != 2 || a[0] != "1" || a[1].(map[string]any)["k"] != true || len(d["e"].(map[string]any)) != 0 {
		t.Errorf("plistDict = %#v", d)
	}
	if _, err := plistDict([]byte(plistHead + "<array/></plist>")); err == nil {
		t.Error("array at the top: no error")
	}
}

// TestSignCommands checks the codesign calls with an identity, which this
// Mac may not have.
func TestSignCommands(t *testing.T) {
	dir := t.TempDir()
	const id = "dev.example.notify"
	const dev = "Apple Development: Jo Example (ABCDE12345)"
	prof := fakeProfile(t, dir, "ABCDE12345."+id, time.Now().Add(time.Hour), timeSensitive)
	ents := entitlementsFile(t, dir, timeSensitive)
	tray := writeFile(t, dir, "notify-demo", "#!/bin/sh\n")
	helper := writeFile(t, dir, "helper", "#!/bin/sh\n")

	var calls [][]string
	var signed string
	orig := runTool
	t.Cleanup(func() { runTool = orig })
	runTool = func(name string, args ...string) error {
		calls = append(calls, append([]string{name}, args...))
		if i := slices.Index(args, "--entitlements"); i >= 0 {
			b, err := os.ReadFile(args[i+1])
			if err != nil {
				return err
			}
			signed = string(b)
		}
		return nil
	}

	app := filepath.Join(dir, "Notify.app")
	s := signing{identity: dev, entitlements: ents, profile: prof, hardened: true}
	if err := run(options{id: id, out: app, version: "1", sign: s, exes: []string{tray, helper}}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"codesign", "--force", "--sign", dev, "--options", "runtime", filepath.Join(app, "Contents", "MacOS", "helper")},
		{"codesign", "--force", "--sign", dev, "--options", "runtime", "--entitlements", "", app},
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %q, want %q", calls, want)
	}
	calls[1][7] = "" // the temporary entitlements file
	for i := range want {
		if !slices.Equal(calls[i], want[i]) {
			t.Errorf("call %d = %q, want %q", i, calls[i], want[i])
		}
	}
	for _, k := range []string{timeSensitive, appIDKey, teamIDKey} {
		if !strings.Contains(signed, "<key>"+k+"</key>") {
			t.Errorf("signed entitlements lack %s:\n%s", k, signed)
		}
	}
	if b, err := os.ReadFile(filepath.Join(app, "Contents", "embedded.provisionprofile")); err != nil || !strings.Contains(string(b), "Test Profile") {
		t.Errorf("embedded profile: %v", err)
	}

	// Refused before anything is written.
	if err := os.RemoveAll(app); err != nil {
		t.Fatal(err)
	}
	if err := run(options{id: id, out: app, sign: signing{identity: adHoc, entitlements: ents}, exes: []string{tray}}); err == nil {
		t.Fatal("ad hoc with a restricted entitlement: no error")
	}
	if _, err := os.Stat(app); !os.IsNotExist(err) {
		t.Errorf("refused bundle was written: %v", err)
	}
}

// TestSignAdHocEntitlements signs for real, ad hoc, with an entitlement
// that needs no profile.
func TestSignAdHocEntitlements(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("codesign is macOS only")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "true")
	if err := copyFile("/usr/bin/true", exe, 0o755); err != nil {
		t.Fatal(err)
	}
	ents := entitlementsFile(t, dir, "com.apple.security.get-task-allow")
	app := filepath.Join(dir, "True.app")
	if err := run(options{id: "dev.example.true", out: app, sign: signing{identity: adHoc, entitlements: ents}, exes: []string{exe}}); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("codesign", "-d", "--entitlements", "-", "--xml", app).CombinedOutput()
	if err != nil {
		t.Fatalf("codesign -d: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "com.apple.security.get-task-allow") {
		t.Errorf("entitlement not in the signature:\n%s", out)
	}
	if out, err := exec.Command(filepath.Join(app, "Contents", "MacOS", "true")).CombinedOutput(); err != nil {
		t.Errorf("signed program does not start: %v\n%s", err, out)
	}
}
