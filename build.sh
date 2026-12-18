#!/bin/bash
# Compila o binário e empacota o AppImage.
set -euo pipefail
cd "$(dirname "$0")"

CGO_ENABLED=0 go build -ldflags="-s -w" -o AppDir/usr/bin/powersaver .

APPIMAGETOOL="${APPIMAGETOOL:-/tmp/appimagetool}"
if [ ! -x "$APPIMAGETOOL" ]; then
    echo "Baixando appimagetool..."
    curl -sL -o "$APPIMAGETOOL" \
        https://github.com/AppImage/appimagetool/releases/download/continuous/appimagetool-x86_64.AppImage
    chmod +x "$APPIMAGETOOL"
fi

ARCH=x86_64 "$APPIMAGETOOL" AppDir powersaver-x86_64.AppImage
echo "Gerado: powersaver-x86_64.AppImage"
