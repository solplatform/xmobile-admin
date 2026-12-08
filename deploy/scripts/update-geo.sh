#!/usr/bin/env bash
# Download and install Sypex Geo City database + build hierarchy cache from TSV
# Usage: bash update-geo.sh
set -euo pipefail

GEO_DIR="${1:-/opt/xmobile/admin/geo}"
BUILD_GEO_LIST="${2:-}"
TIMESTAMP=$(date -u +"%Y-%m-%d %H:%M:%S UTC")

mkdir -p "$GEO_DIR"
cd "$GEO_DIR"

echo "[$TIMESTAMP] === Starting Sypex Geo update ===" >> "$GEO_DIR/update.log"

# --- Download database ---
TEMP_DIR=$(mktemp -d)

echo "[$TIMESTAMP] Downloading SxGeoCity_utf8.zip..." >> "$GEO_DIR/update.log"
if curl -L -o "$TEMP_DIR/SxGeoCity_utf8.zip" "https://sypexgeo.net/files/SxGeoCity_utf8.zip" 2>/dev/null; then
    DAT_FILE=$(unzip -o "$TEMP_DIR/SxGeoCity_utf8.zip" -d "$TEMP_DIR/" 2>/dev/null | grep '\.dat$' | head -1 | awk '{print $NF}')
    if [ -n "$DAT_FILE" ]; then
        cp "$TEMP_DIR/$DAT_FILE" "$GEO_DIR/SxGeoCity.dat"
        chown xmobile:xmobile "$GEO_DIR/SxGeoCity.dat" 2>/dev/null || true
        chmod 644 "$GEO_DIR/SxGeoCity.dat" 2>/dev/null || true
        echo "[$TIMESTAMP] Extracted SxGeoCity.dat ($(ls -lh "$GEO_DIR/SxGeoCity.dat" | awk '{print $5}'))" >> "$GEO_DIR/update.log"
    else
        echo "[$TIMESTAMP] FAILED: no .dat file found" >> "$GEO_DIR/update.log"
        rm -rf "$TEMP_DIR"
        exit 1
    fi
else
    echo "[$TIMESTAMP] FAILED to download SxGeoCity_utf8.zip" >> "$GEO_DIR/update.log"
    rm -rf "$TEMP_DIR"
    exit 1
fi

# --- Download & extract TSV info for hierarchy ---
echo "[$TIMESTAMP] Downloading SxGeo_Info.zip..." >> "$GEO_DIR/update.log"
INFO_DIR="$GEO_DIR/SxGeo_Info"
if curl -L -o "$TEMP_DIR/SxGeo_Info.zip" "https://sypexgeo.net/files/SxGeo_Info.zip" 2>/dev/null; then
    mkdir -p "$INFO_DIR"
    unzip -o "$TEMP_DIR/SxGeo_Info.zip" -d "$INFO_DIR/" 2>/dev/null
    # Unzip produces SxGeo_Info/ inside, flatten it
    if [ -d "$INFO_DIR/SxGeo_Info" ]; then
        mv "$INFO_DIR/SxGeo_Info/"* "$INFO_DIR/" 2>/dev/null || true
        rmdir "$INFO_DIR/SxGeo_Info" 2>/dev/null || true
    fi
    # Verify TSV files
    if [ -f "$INFO_DIR/city.tsv" ] && [ -f "$INFO_DIR/region.tsv" ] && [ -f "$INFO_DIR/country.tsv" ]; then
        chown -R xmobile:xmobile "$INFO_DIR" 2>/dev/null || true
        chmod -R 644 "$INFO_DIR" 2>/dev/null || true
        echo "[$TIMESTAMP] TSV info downloaded to $INFO_DIR" >> "$GEO_DIR/update.log"
    else
        echo "[$TIMESTAMP] WARNING: TSV files not found in extracted archive" >> "$GEO_DIR/update.log"
        rm -rf "$INFO_DIR"
    fi
else
    echo "[$TIMESTAMP] WARNING: Failed to download SxGeo_Info.zip — hierarchy cache won't be built" >> "$GEO_DIR/update.log"
fi

# --- Build hierarchy cache ---
if [ -n "$BUILD_GEO_LIST" ] && [ -f "$BUILD_GEO_LIST" ] && [ -d "$INFO_DIR" ]; then
    echo "[$TIMESTAMP] Building hierarchy cache from TSV..." >> "$GEO_DIR/update.log"
    if "$BUILD_GEO_LIST" "$INFO_DIR" >> "$GEO_DIR/update.log" 2>&1; then
        echo "[$TIMESTAMP] Hierarchy cache built successfully" >> "$GEO_DIR/update.log"
        chown xmobile:xmobile "$GEO_DIR/SxGeoCity_hierarchy.json" 2>/dev/null || true
        chmod 644 "$GEO_DIR/SxGeoCity_hierarchy.json" 2>/dev/null || true
    else
        echo "[$TIMESTAMP] WARNING: hierarchy cache build failed" >> "$GEO_DIR/update.log"
    fi
elif [ -z "$BUILD_GEO_LIST" ]; then
    echo "[$TIMESTAMP] Skipping hierarchy build: build-geo-list not found" >> "$GEO_DIR/update.log"
elif [ ! -d "$INFO_DIR" ]; then
    echo "[$TIMESTAMP] Skipping hierarchy build: SxGeo_Info not available" >> "$GEO_DIR/update.log"
fi

echo "[$TIMESTAMP] === Update complete ===" >> "$GEO_DIR/update.log"

# Clean up
rm -rf "$TEMP_DIR"

echo "Sypex Geo City database updated successfully"
