// Command bundle wraps an executable into a minimal macOS application bundle,
// enough for APIs that want a bundle identifier, such as notifications,
// login items (github.com/timzifer/appkit/login) or keychain items behind
// Touch ID (github.com/timzifer/appkit/secureenclave):
//
//	go build -o build/notify-demo ./examples/notify
//	go run github.com/timzifer/appkit/cmd/bundle@latest -id dev.example.notify -o ~/Applications/NotifyDemo.app build/notify-demo
//	~/Applications/NotifyDemo.app/Contents/MacOS/notify-demo   # stdout stays in the terminal
//
// Pin a version instead of @latest in a Makefile or go generate line. Inside
// a module that requires appkit, "go run github.com/timzifer/appkit/cmd/bundle"
// uses the version in go.mod.
//
// The bundle is an agent (LSUIElement): no Dock icon, as befits a tray
// application. On macOS the bundle is signed ad hoc (codesign -s -) so the
// signature covers Info.plist, and registered with LaunchServices
// (lsregister -f) so system services such as notifications know it; elsewhere
// both are skipped. Keep bundles out of /tmp: macOS may refuse to register
// applications there.
//
// Further executables after the first go to Contents/MacOS as well, and each
// -agent plist goes to Contents/Library/LaunchAgents, where
// github.com/timzifer/appkit/login.Agent registers it with launchd. That is
// how a tray application ships a background job (a backup, a sync) that runs
// while the tray is not running:
//
//	go run github.com/timzifer/appkit/cmd/bundle@latest -id dev.example.backup -o ~/Applications/Backup.app \
//		-agent dev.example.backup.agent.plist build/backup-tray build/backup-agent
//
// An agent plist names its executable with BundleProgram, a path relative to
// the bundle (Contents/MacOS/backup-agent), not with Program; bundle checks
// that for XML plists and that the executable is in the bundle.
//
// -plist KEY=VALUE adds a string to Info.plist, such as the usage
// description a privacy prompt shows (NSFocusStatusUsageDescription for
// github.com/timzifer/appkit/focus, NSBluetoothAlwaysUsageDescription, ...).
// It is repeatable; keys bundle sets itself are refused:
//
//	go run github.com/timzifer/appkit/cmd/bundle@latest -id dev.example.notify -o ~/Applications/NotifyDemo.app \
//		-plist NSFocusStatusUsageDescription="Hold approvals back while you focus." build/notify-demo
//
// -icon gives the bundle an icon, which notifications and system dialogs
// (Touch ID prompts, privacy requests) show for the application. It takes an
// .icns file as is, or a square PNG of at least 512x512 (1024x1024 for the
// largest Retina size), which bundle converts itself, so no Xcode tools are
// needed:
//
//	go run github.com/timzifer/appkit/cmd/bundle@latest -id dev.example.notify -o ~/Applications/NotifyDemo.app \
//		-icon assets/icon-1024.png build/notify-demo
//
// By default the bundle is signed ad hoc, which suits development on this
// Mac. For entitlements, distribution or notarization, sign with an identity
// from the keychain:
//
//	go run github.com/timzifer/appkit/cmd/bundle@latest -id dev.example.notify -o ~/Applications/NotifyDemo.app \
//		-sign "Apple Development: Jo Example (ABCDE12345)" \
//		-entitlements notify.entitlements -profile NotifyDemo.provisionprofile build/notify-demo
//
// The flags for that:
//
//   - -sign IDENTITY signs the bundle and every nested executable with that
//     identity; "-" (the default on macOS) signs ad hoc, -sign=false not at
//     all.
//   - -entitlements FILE goes to the main executable only.
//   - -profile FILE is embedded as Contents/embedded.provisionprofile.
//     Entitlements under com.apple.developer. (time-sensitive notifications,
//     iCloud, ...) need one: without it, or with one that does not grant
//     them, macOS kills the program at launch, so bundle refuses. It checks
//     that the profile is for this bundle identifier and not expired, and
//     adds the application and team identifier entitlements the profile
//     expects, as Xcode does. A profile needs an identity, not ad hoc.
//   - -hardened signs with the hardened runtime (--options runtime), which
//     notarization requires; on by default with an identity.
//
// It is still a development aid, not a packaging tool: no notarization, no
// disk images or installers.
package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

var bundleIDRe = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)

func main() {
	id := flag.String("id", "", "bundle identifier, e.g. dev.example.tray (required)")
	out := flag.String("o", "", "output path of the .app (required)")
	name := flag.String("name", "", "display name (default: the .app's base name)")
	version := flag.String("version", "0.0.0", "CFBundleShortVersionString")
	defaultSign := ""
	if runtime.GOOS == "darwin" {
		defaultSign = adHoc
	}
	sign := flag.String("sign", defaultSign, "codesign identity, such as \"Developer ID Application: ...\"; - signs ad hoc, false not at all")
	entitlements := flag.String("entitlements", "", "entitlements plist for the main executable")
	profile := flag.String("profile", "", "provisioning profile to embed as Contents/embedded.provisionprofile (needed for com.apple.developer.* entitlements)")
	hardened := flag.Bool("hardened", false, "sign with the hardened runtime (--options runtime); default: on with an identity, off ad hoc")
	icon := flag.String("icon", "", "application icon: an .icns file, or a square PNG of at least 512x512")
	register := flag.Bool("register", runtime.GOOS == "darwin", "register the bundle with LaunchServices (lsregister)")
	var agents []string
	flag.Func("agent", "LaunchAgent plist to copy into Contents/Library/LaunchAgents (repeatable)", func(s string) error {
		agents = append(agents, s)
		return nil
	})
	plist := map[string]string{}
	flag.Func("plist", "KEY=VALUE: an extra Info.plist string, such as a usage description (repeatable)", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return errors.New("want KEY=VALUE")
		}
		if _, dup := plist[k]; dup {
			return fmt.Errorf("%s twice", k)
		}
		plist[k] = v
		return nil
	})
	flag.Usage = func() {
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "usage: bundle -id ID -o Name.app [flags] EXECUTABLE [MORE_EXECUTABLES...]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *id == "" || *out == "" || flag.NArg() < 1 {
		flag.Usage()
		os.Exit(2)
	}
	s := signing{identity: signIdentity(*sign), entitlements: *entitlements, profile: *profile}
	s.hardened = s.identity != "" && s.identity != adHoc
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "hardened" {
			s.hardened = *hardened
		}
	})
	opts := options{
		id: *id, out: *out, name: *name, version: *version,
		icon: *icon, sign: s, register: *register,
		exes: flag.Args(), agents: agents, plist: plist,
	}
	if err := run(opts); err != nil {
		fmt.Fprintln(os.Stderr, "bundle:", err)
		os.Exit(1)
	}
}

// options are the command line of bundle. exes[0] is the main executable.
type options struct {
	id, out, name, version string
	icon                   string // .icns or .png; empty for none
	sign                   signing
	register               bool
	exes                   []string
	agents                 []string          // LaunchAgent plists
	plist                  map[string]string // extra Info.plist strings
}

func run(o options) error {
	id, out, name, version, register := o.id, o.out, o.name, o.version, o.register
	if len(o.exes) == 0 {
		return errors.New("no executable")
	}
	exe := o.exes[0]
	if !bundleIDRe.MatchString(id) {
		return fmt.Errorf("bundle identifier %q: want reverse-DNS letters, digits and hyphens, like dev.example.tray", id)
	}
	if !strings.HasSuffix(out, ".app") {
		return fmt.Errorf("output %q must end in .app", out)
	}
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(out), ".app")
	}
	exeName := filepath.Base(exe)
	plan, err := planSigning(o.sign, id)
	if err != nil {
		return err
	}

	// Start from scratch: leftovers of an earlier build would break the
	// signature.
	if err := os.RemoveAll(out); err != nil {
		return err
	}
	macOS := filepath.Join(out, "Contents", "MacOS")
	if err := os.MkdirAll(macOS, 0o755); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, e := range o.exes {
		base := filepath.Base(e)
		if seen[base] {
			return fmt.Errorf("two executables named %s", base)
		}
		seen[base] = true
		if err := copyFile(e, filepath.Join(macOS, base), 0o755); err != nil {
			return err
		}
	}
	if err := copyAgents(out, o.agents); err != nil {
		return err
	}
	info := map[string]any{
		"CFBundleIdentifier":            id,
		"CFBundleName":                  name,
		"CFBundleDisplayName":           name,
		"CFBundleExecutable":            exeName,
		"CFBundlePackageType":           "APPL",
		"CFBundleInfoDictionaryVersion": "6.0",
		"CFBundleShortVersionString":    version,
		"CFBundleVersion":               version,
		"LSUIElement":                   true,
		"NSHighResolutionCapable":       true,
	}
	for k, v := range o.plist {
		if _, ok := info[k]; ok || k == "CFBundleIconFile" {
			return fmt.Errorf("-plist %s: bundle sets this key itself", k)
		}
		info[k] = v
	}
	if o.icon != "" {
		// Before signing: the signature covers Contents/Resources.
		if err := writeIcon(out, o.icon); err != nil {
			return err
		}
		info["CFBundleIconFile"] = "AppIcon"
	}
	if err := plan.embedProfile(out); err != nil {
		return err
	}
	plist, err := infoPlist(info)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "Contents", "Info.plist"), plist, 0o644); err != nil {
		return err
	}

	if temporary(out) {
		fmt.Fprintln(os.Stderr, "bundle: warning:", out, "is in a temporary folder; macOS services (notifications) may refuse to register it - prefer ~/Applications")
	}
	// The agent's signature is the one its privacy grants and registration
	// attach to.
	var nested []string
	for _, e := range o.exes[1:] {
		nested = append(nested, filepath.Join(macOS, filepath.Base(e)))
	}
	if err := plan.sign(out, nested); err != nil {
		return err
	}
	if register {
		abs, err := filepath.Abs(out)
		if err != nil {
			return err
		}
		// Services such as usernoted look applications up in LaunchServices;
		// a bundle that was never opened through Finder or open(1) is unknown.
		if err := runTool(lsregister, "-f", abs); err != nil {
			return err
		}
	}
	return nil
}

// copyAgents copies LaunchAgent plists into Contents/Library/LaunchAgents of
// the bundle at out, after checking that each one starts an executable inside
// the bundle.
func copyAgents(out string, agents []string) error {
	if len(agents) == 0 {
		return nil
	}
	dir := filepath.Join(out, "Contents", "Library", "LaunchAgents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, a := range agents {
		base := filepath.Base(a)
		if !strings.HasSuffix(base, ".plist") {
			return fmt.Errorf("agent %s: want a .plist file", a)
		}
		if seen[base] {
			return fmt.Errorf("two agents named %s", base)
		}
		seen[base] = true
		data, err := os.ReadFile(a)
		if err != nil {
			return err
		}
		if err := checkAgent(out, base, data); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, base), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// checkAgent checks an XML agent plist: launchd starts a bundled agent from
// BundleProgram, a path relative to the bundle, and ignores it with Program
// alone. A binary plist is copied unchecked.
func checkAgent(out, name string, data []byte) error {
	if bytes.HasPrefix(data, []byte("bplist")) {
		fmt.Fprintf(os.Stderr, "bundle: warning: agent %s is a binary plist; BundleProgram not checked\n", name)
		return nil
	}
	keys, err := plistStrings(data)
	if err != nil {
		return fmt.Errorf("agent %s: %w", name, err)
	}
	if keys["Label"] == "" {
		return fmt.Errorf("agent %s: no Label", name)
	}
	prog := keys["BundleProgram"]
	if prog == "" {
		if keys["Program"] != "" {
			return fmt.Errorf("agent %s: has Program but no BundleProgram; a bundled agent names its executable relative to the bundle, e.g. <key>BundleProgram</key><string>Contents/MacOS/agent</string>", name)
		}
		return fmt.Errorf("agent %s: no BundleProgram (e.g. Contents/MacOS/agent)", name)
	}
	if filepath.IsAbs(prog) || strings.Contains("/"+filepath.ToSlash(prog)+"/", "/../") {
		return fmt.Errorf("agent %s: BundleProgram %q must be a path inside the bundle", name, prog)
	}
	fi, err := os.Stat(filepath.Join(out, filepath.FromSlash(prog)))
	if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
		return fmt.Errorf("agent %s: BundleProgram %s is not an executable in the bundle; pass it as an extra EXECUTABLE", name, prog)
	}
	return nil
}

// plistStrings returns the string values of the top-level dictionary of an
// XML property list.
func plistStrings(data []byte) (map[string]string, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = false // the DOCTYPE
	out := map[string]string{}
	depth, key := 0, ""
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("not an XML property list: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth != 3 { // plist > dict > key|value
				continue
			}
			var text string
			if t.Name.Local == "key" || t.Name.Local == "string" {
				if err := d.DecodeElement(&text, &t); err != nil {
					return nil, err
				}
				depth--
			}
			switch t.Name.Local {
			case "key":
				key = text
			case "string":
				out[key] = text
				key = ""
			default:
				key = ""
			}
		case xml.EndElement:
			depth--
		}
	}
	return out, nil
}

const lsregister = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

// runTool runs a tool, its output to ours; a variable for tests.
var runTool = func(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(name), err)
	}
	return nil
}

// temporary reports whether path lies in a temporary folder (/tmp, the
// per-user $TMPDIR under /var/folders), symlinks resolved.
func temporary(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(dir, filepath.Base(abs))
	}
	for _, prefix := range []string{"/tmp/", "/private/tmp/", "/var/folders/", "/private/var/folders/"} {
		if strings.HasPrefix(abs, prefix) {
			return true
		}
	}
	return false
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if fi, err := in.Stat(); err != nil {
		return err
	} else if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	o, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(o, in); err != nil {
		_ = o.Close()
		return err
	}
	return o.Close()
}

// infoPlist renders a flat dictionary of strings and booleans as an XML
// property list, keys sorted.
func infoPlist(entries map[string]any) ([]byte, error) {
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var b bytes.Buffer
	b.WriteString(xml.Header)
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	for _, k := range keys {
		b.WriteString("\t<key>")
		if err := xml.EscapeText(&b, []byte(k)); err != nil {
			return nil, err
		}
		b.WriteString("</key>\n")
		switch v := entries[k].(type) {
		case string:
			b.WriteString("\t<string>")
			if err := xml.EscapeText(&b, []byte(v)); err != nil {
				return nil, err
			}
			b.WriteString("</string>\n")
		case bool:
			if v {
				b.WriteString("\t<true/>\n")
			} else {
				b.WriteString("\t<false/>\n")
			}
		default:
			return nil, errors.New("plist: unsupported value for " + k)
		}
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes(), nil
}
