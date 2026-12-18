#!/bin/sh
# Builds examples/demo into build/AppKitDemo.app with the URL scheme
# appkitdemo:// and ad-hoc signs it. An optional argument sets
# APPKIT_DEMO_LOG for the bundle (LSEnvironment), so a test can read what
# happened.
set -eu
cd "$(dirname "$0")/../.."
app=build/AppKitDemo.app
rm -rf "$app"
mkdir -p "$app/Contents/MacOS"
CGO_ENABLED=0 go build -o "$app/Contents/MacOS/AppKitDemo" ./examples/demo
env=""
if [ $# -gt 0 ]; then
	env="<key>LSEnvironment</key><dict><key>APPKIT_DEMO_LOG</key><string>$1</string></dict>"
fi
cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.github.timzifer.appkit.demo</string>
<key>CFBundleName</key><string>AppKitDemo</string>
<key>CFBundleExecutable</key><string>AppKitDemo</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleShortVersionString</key><string>0.0.0</string>
<key>LSMinimumSystemVersion</key><string>13.0</string>
<key>NSHighResolutionCapable</key><true/>
<key>CFBundleURLTypes</key><array><dict>
	<key>CFBundleURLName</key><string>AppKit Demo</string>
	<key>CFBundleURLSchemes</key><array><string>appkitdemo</string></array>
</dict></array>
$env
</dict></plist>
PLIST
codesign --force --sign - "$app" >/dev/null 2>&1 || true
/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -f "$app"
echo "$app"
