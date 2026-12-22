package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunWritesBundle(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "demo")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(dir, "Demo.app")
	if err := run(options{id: "dev.example.demo", out: app, version: "1.2.3", exes: []string{exe}}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(app, "Contents", "MacOS", "demo")); err != nil || fi.Mode()&0o111 == 0 {
		t.Fatalf("executable missing or not executable: %v", err)
	}
	plist, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<key>CFBundleIdentifier</key>\n\t<string>dev.example.demo</string>",
		"<key>CFBundleExecutable</key>\n\t<string>demo</string>",
		"<key>CFBundleName</key>\n\t<string>Demo</string>",
		"<key>LSUIElement</key>\n\t<true/>",
	} {
		if !strings.Contains(string(plist), want) {
			t.Errorf("Info.plist lacks %q:\n%s", want, plist)
		}
	}
}

func TestRunRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct{ id, out string }{
		{"nodots", filepath.Join(dir, "A.app")},
		{"dev.example.a b", filepath.Join(dir, "A.app")},
		{"dev.example.a", filepath.Join(dir, "A")},
	} {
		if err := run(options{id: c.id, out: c.out, version: "0", exes: []string{"/bin/sh"}}); err == nil {
			t.Errorf("run(%q, %q) succeeded", c.id, c.out)
		}
	}
}

func TestTemporary(t *testing.T) {
	for path, want := range map[string]bool{
		"/tmp/A.app":                        true,
		"/private/tmp/A.app":                true,
		"/var/folders/xy/T/A.app":           true,
		"/Users/someone/Applications/A.app": false,
		"/Volumes/Development/build/A.app":  false,
	} {
		if got := temporary(path); got != want {
			t.Errorf("temporary(%q) = %v, want %v", path, got, want)
		}
	}
}

const agentPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>dev.example.demo.agent</string>
	<key>%s</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array><string>ignored</string></array>
	<key>RunAtLoad</key>
	<true/>
</dict>
</plist>
`

func TestRunCopiesAgents(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	tray := write("demo", "#!/bin/sh\n", 0o755)
	agentExe := write("demo-agent", "#!/bin/sh\n", 0o755)
	good := write("dev.example.demo.agent.plist", fmt.Sprintf(agentPlist, "BundleProgram", "Contents/MacOS/demo-agent"), 0o644)
	app := filepath.Join(dir, "Demo.app")
	if err := run(options{id: "dev.example.demo", out: app, exes: []string{tray, agentExe}, agents: []string{good}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Contents/MacOS/demo", "Contents/MacOS/demo-agent", "Contents/Library/LaunchAgents/dev.example.demo.agent.plist"} {
		if _, err := os.Stat(filepath.Join(app, p)); err != nil {
			t.Error(err)
		}
	}
	plist, _ := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	if !strings.Contains(string(plist), "<key>CFBundleExecutable</key>\n\t<string>demo</string>") {
		t.Errorf("main executable is not the first one:\n%s", plist)
	}

	for name, c := range map[string]struct {
		key, value string
		exes       []string
		want       string
	}{
		"program":     {"Program", "/usr/local/bin/demo-agent", []string{tray, agentExe}, "no BundleProgram"},
		"missing exe": {"BundleProgram", "Contents/MacOS/demo-agent", []string{tray}, "not an executable"},
		"absolute":    {"BundleProgram", "/Contents/MacOS/demo-agent", []string{tray, agentExe}, "inside the bundle"},
		"escape":      {"BundleProgram", "Contents/../../demo-agent", []string{tray, agentExe}, "inside the bundle"},
	} {
		bad := write("bad."+strings.ReplaceAll(name, " ", "-")+".plist", fmt.Sprintf(agentPlist, c.key, c.value), 0o644)
		err := run(options{id: "dev.example.demo", out: app, exes: c.exes, agents: []string{bad}})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: run = %v, want error containing %q", name, err, c.want)
		}
	}
}

func TestRunExtraPlist(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "demo")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(dir, "Demo.app")
	extra := map[string]string{"NSFocusStatusUsageDescription": "Hold <approvals> back & tell why."}
	if err := run(options{id: "dev.example.demo", out: app, version: "1", exes: []string{exe}, plist: extra}); err != nil {
		t.Fatal(err)
	}
	plist, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "<key>NSFocusStatusUsageDescription</key>\n\t<string>Hold &lt;approvals&gt; back &amp; tell why.</string>"; !strings.Contains(string(plist), want) {
		t.Errorf("Info.plist lacks %q:\n%s", want, plist)
	}

	for _, k := range []string{"CFBundleIdentifier", "LSUIElement", "CFBundleIconFile"} {
		err := run(options{id: "dev.example.demo", out: app, version: "1", exes: []string{exe}, plist: map[string]string{k: "x"}})
		if err == nil {
			t.Errorf("-plist %s=x: no error", k)
		}
	}
}
