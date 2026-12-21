/*
 * Copyright (c) 2010-2023 Belledonne Communications SARL.
 *
 * This file is part of xmobile-admin
 * (see https://github.com/xrpchange/xmobile-admin).
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program. If not, see <http://www.gnu.org/licenses/>.
 */
package geo

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/night-codes/go-sypexgeo"
)

// GeoResult is the API response for geolocation.
// All text fields (region, city) are in English when available.
type GeoResult struct {
	Country  string  `json:"country"`
	Region   string  `json:"region"`
	City     string  `json:"city"`
	District string  `json:"district,omitempty"`
	Lat      float64 `json:"lat,omitempty"`
	Lng      float64 `json:"lng,omitempty"`
	// RegionID and CityID are Sypex Geo IDs for precise tracking.
	RegionID int `json:"region_id,omitempty"`
	CityID   int `json:"city_id,omitempty"`
}

// GeoHierarchy is the full hierarchy: countries → regions → cities.
type GeoHierarchy struct {
	Countries []GeoCountry `json:"countries"`
}

// GeoCountry represents a country with its regions.
type GeoCountry struct {
	CountryID int         `json:"country_id"`
	Country   string      `json:"country"`
	Regions   []GeoRegion `json:"regions,omitempty"`
}

// GeoRegion represents a region with its cities.
type GeoRegion struct {
	RegionID int       `json:"region_id"`
	Region   string    `json:"region"`
	Cities   []GeoCity `json:"cities,omitempty"`
}

// GeoCity represents a city with its ID.
type GeoCity struct {
	CityID   int    `json:"city_id"`
	CityName string `json:"city"`
}

// ErrNotLoaded is returned when the geo database is not loaded.
var ErrNotLoaded = &NotLoadedError{}

// NotLoadedError is returned when the geo database is not loaded.
type NotLoadedError struct{}

func (e *NotLoadedError) Error() string {
	return "geo database not loaded"
}

// Manager handles IP geolocation via Sypex Geo City database.
type Manager struct {
	mu     sync.RWMutex
	geo    sypexgeo.SxGEO
	log    *log.Logger
	loaded bool

	// Hierarchy is loaded lazily from a pre-built JSON cache file on first request.
	// Using RWMutex instead of sync.Once so that a nil hierarchy (e.g. after file
	// deletion or server restart) is always re-tried instead of caching a "not found"
	// error forever.
	hierarchy *GeoHierarchy
	cachePath string
}

// NewManager creates a new geo manager using Sypex Geo City database.
func NewManager(logger *log.Logger, dbPath string) *Manager {
	m := &Manager{
		log: logger,
	}

	// Load Sypex Geo database
	geo := sypexgeo.New(dbPath)
	if geo.Version == 0 {
		logger.Printf("geo: Sypex Geo database not loaded from %s", dbPath)
		return m
	}

	m.geo = geo
	m.loaded = true
	m.cachePath = dbPath[:len(dbPath)-len(".dat")] + "_hierarchy.json"
	logger.Printf("geo: loaded Sypex Geo City v%.1f (updated: %d), hierarchy cache: %s", geo.Version, geo.Updated, m.cachePath)

	return m
}

// GetGeo looks up geolocation for an IP address.
// Returns English names for region/city when available.
func (m *Manager) GetGeo(ip net.IP) GeoResult {
	if ip.IsLoopback() || ip.IsPrivate() {
		return GeoResult{}
	}

	ipStr := ip.String()

	if !m.loaded {
		return GeoResult{}
	}

	result, err := m.geo.Info(ipStr)
	if err != nil {
		return GeoResult{}
	}

	// Check if we got valid data
	if result.Country.ISO == "" {
		return GeoResult{}
	}

	out := GeoResult{
		Country:  result.Country.ISO,
		RegionID: int(result.Region.ID),
		CityID:   int(result.City.ID),
	}

	// Prefer English names, fallback to Russian
	if result.City.NameEn != "" {
		out.City = result.City.NameEn
	} else {
		out.City = result.City.NameRu
	}

	if result.Region.NameEn != "" {
		out.Region = result.Region.NameEn
	} else {
		out.Region = result.Region.NameRu
	}

	// Coordinates from city (float32 -> float64)
	out.Lat = float64(result.City.Lat)
	out.Lng = float64(result.City.Lon)

	return out
}

// GetHierarchy returns the full geo hierarchy (countries → regions → cities).
// Results are loaded lazily from a pre-built JSON cache file on first request.
// If the cache file is missing, returns an empty hierarchy (graceful
// degradation) without caching it, so a later build-geo-list/Geo update is
// picked up on the next request.
func (m *Manager) GetHierarchy() (*GeoHierarchy, error) {
	if !m.loaded {
		return nil, ErrNotLoaded
	}

	m.mu.RLock()
	if m.hierarchy != nil {
		h := m.hierarchy
		m.mu.RUnlock()
		return h, nil
	}
	m.mu.RUnlock()

	// Lazy load on first access (or after UpdateGeo reset it to nil).
	m.mu.Lock()
	defer m.mu.Unlock()

	// Double-check after acquiring write lock.
	if m.hierarchy != nil {
		return m.hierarchy, nil
	}

	h, err := m.loadHierarchyCache()
	if err != nil {
		if os.IsNotExist(err) {
			m.log.Printf("geo: hierarchy cache not found at %s — dropdowns unavailable (run build-geo-list or POST /geo/update)", m.cachePath)
			return &GeoHierarchy{}, nil
		}
		return nil, err
	}
	m.hierarchy = h
	return h, nil
}

// loadHierarchyCache loads hierarchy from the JSON cache file.
// Returns os.ErrNotExist when the file does not exist yet.
func (m *Manager) loadHierarchyCache() (*GeoHierarchy, error) {
	data, err := os.ReadFile(m.cachePath)
	if err != nil {
		return nil, err
	}

	var hierarchy GeoHierarchy
	if err := json.Unmarshal(data, &hierarchy); err != nil {
		return nil, err
	}

	m.log.Printf("geo: loaded hierarchy from cache (%d countries)", len(hierarchy.Countries))
	return &hierarchy, nil
}

// Close releases resources.
func (m *Manager) Close() {
	m.geo = sypexgeo.SxGEO{}
	m.loaded = false
}

// IsLoaded returns true if the Sypex Geo database is loaded.
func (m *Manager) IsLoaded() bool {
	return m.loaded
}

// GeoCountrySimple is a minimal country representation for dropdowns.
type GeoCountrySimple struct {
	CountryID  int    `json:"country_id"`
	CountryISO string `json:"country"`
}

// GetCountries returns a list of all country ISO codes from the hierarchy.
func (m *Manager) GetCountries() ([]GeoCountrySimple, error) {
	h, err := m.GetHierarchy()
	if err != nil {
		return nil, err
	}
	out := make([]GeoCountrySimple, len(h.Countries))
	for i, c := range h.Countries {
		out[i] = GeoCountrySimple{CountryID: c.CountryID, CountryISO: c.Country}
	}
	return out, nil
}

// GeoRegionSimple is a minimal region representation for dropdowns.
type GeoRegionSimple struct {
	RegionID   int    `json:"region_id"`
	RegionName string `json:"region"`
}

// GeoCitySimple is a minimal city representation for dropdowns.
type GeoCitySimple struct {
	CityID   int    `json:"city_id"`
	CityName string `json:"city"`
}

// GetRegions returns a list of region names for the given country ISO code.
func (m *Manager) GetRegions(countryISO string) ([]GeoRegionSimple, error) {
	h, err := m.GetHierarchy()
	if err != nil {
		return nil, err
	}
	countryISO = strings.ToUpper(strings.TrimSpace(countryISO))
	for _, c := range h.Countries {
		if c.Country == countryISO {
			regions := make([]GeoRegionSimple, len(c.Regions))
			for i, r := range c.Regions {
				regions[i] = GeoRegionSimple{RegionID: r.RegionID, RegionName: r.Region}
			}
			return regions, nil
		}
	}
	return []GeoRegionSimple{}, nil
}

// GetRegionsByID returns a list of regions for the given country ID.
func (m *Manager) GetRegionsByID(countryID int) ([]GeoRegionSimple, error) {
	h, err := m.GetHierarchy()
	if err != nil {
		return nil, err
	}
	for _, c := range h.Countries {
		if c.CountryID == countryID {
			regions := make([]GeoRegionSimple, len(c.Regions))
			for i, r := range c.Regions {
				regions[i] = GeoRegionSimple{RegionID: r.RegionID, RegionName: r.Region}
			}
			return regions, nil
		}
	}
	return []GeoRegionSimple{}, nil
}

// GetCities returns a list of cities for the given country and region.
func (m *Manager) GetCities(countryISO, region string) ([]GeoCitySimple, error) {
	h, err := m.GetHierarchy()
	if err != nil {
		return nil, err
	}
	countryISO = strings.ToUpper(strings.TrimSpace(countryISO))
	region = strings.TrimSpace(region)
	for _, c := range h.Countries {
		if c.Country == countryISO {
			for _, r := range c.Regions {
				if r.Region == region {
					cities := make([]GeoCitySimple, len(r.Cities))
					for i, city := range r.Cities {
						cities[i] = GeoCitySimple{CityID: city.CityID, CityName: city.CityName}
					}
					return cities, nil
				}
			}
			return []GeoCitySimple{}, nil
		}
	}
	return nil, fmt.Errorf("country %q not found", countryISO)
}

// GetCitiesByRegionID returns a list of cities for the given region ID.
func (m *Manager) GetCitiesByRegionID(regionID int) ([]GeoCitySimple, error) {
	h, err := m.GetHierarchy()
	if err != nil {
		return nil, err
	}
	for _, c := range h.Countries {
		for _, r := range c.Regions {
			if r.RegionID == regionID {
				cities := make([]GeoCitySimple, len(r.Cities))
				for i, city := range r.Cities {
					cities[i] = GeoCitySimple{
						CityID:   city.CityID,
						CityName: city.CityName,
					}
				}
				return cities, nil
			}
		}
	}
	return []GeoCitySimple{}, nil
}

// UpdateGeo downloads Sypex Geo databases, extracts TSV files,
// rebuilds the hierarchy JSON, and atomically replaces the .dat file.
func (m *Manager) UpdateGeo(cityURL, infoURL, targetDir string) error {
	tmpDir, err := os.MkdirTemp("", "geo-update-*")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	m.log.Printf("geo-update: downloading from %s and %s", cityURL, infoURL)

	// Download SxGeoCity_utf8.zip
	cityZipPath := filepath.Join(tmpDir, "SxGeoCity_utf8.zip")
	if err := m.downloadFile(cityURL, cityZipPath); err != nil {
		return fmt.Errorf("download city: %w", err)
	}

	// Download SxGeo_Info.zip
	infoZipPath := filepath.Join(tmpDir, "SxGeo_Info.zip")
	if err := m.downloadFile(infoURL, infoZipPath); err != nil {
		return fmt.Errorf("download info: %w", err)
	}

	// Extract SxGeoCity_utf8.zip → get .dat file
	cityExtractDir := filepath.Join(tmpDir, "city")
	if err := os.MkdirAll(cityExtractDir, 0755); err != nil {
		return fmt.Errorf("mkdir city: %w", err)
	}
	if err := unzip(cityZipPath, cityExtractDir); err != nil {
		return fmt.Errorf("extract city: %w", err)
	}

	// Find .dat file in extracted content
	datFile, err := findFile(cityExtractDir, ".dat")
	if err != nil {
		return fmt.Errorf("find dat: %w", err)
	}

	// Extract SxGeo_Info.zip → get TSV files
	infoExtractDir := filepath.Join(tmpDir, "info")
	if err := os.MkdirAll(infoExtractDir, 0755); err != nil {
		return fmt.Errorf("mkdir info: %w", err)
	}
	if err := unzip(infoZipPath, infoExtractDir); err != nil {
		return fmt.Errorf("extract info: %w", err)
	}

	// Build hierarchy from TSV
	m.log.Printf("geo-update: building hierarchy from TSV")
	hierarchy, err := buildHierarchyFromTSV(infoExtractDir)
	if err != nil {
		return fmt.Errorf("build hierarchy: %w", err)
	}

	// Marshal hierarchy JSON
	hierarchyJSON, err := json.MarshalIndent(hierarchy, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal hierarchy: %w", err)
	}

	// Atomic replacement: .dat file
	newDatPath := filepath.Join(targetDir, "SxGeoCity.dat")
	tmpDat := newDatPath + ".tmp"
	if err := os.WriteFile(tmpDat, []byte{}, 0644); err != nil {
		_ = os.Remove(tmpDat)
		return fmt.Errorf("prepare dat target: %w", err)
	}
	// Copy .dat content
	datData, err := os.ReadFile(datFile)
	if err != nil {
		return fmt.Errorf("read dat: %w", err)
	}
	if err := os.WriteFile(tmpDat, datData, 0644); err != nil {
		_ = os.Remove(tmpDat)
		return fmt.Errorf("write dat: %w", err)
	}
	if err := os.Rename(tmpDat, newDatPath); err != nil {
		_ = os.Remove(tmpDat)
		return fmt.Errorf("rename dat: %w", err)
	}

	// Atomic replacement: hierarchy JSON
	newHierarchyPath := m.cachePath
	tmpHierarchy := newHierarchyPath + ".tmp"
	if err := os.WriteFile(tmpHierarchy, hierarchyJSON, 0644); err != nil {
		_ = os.Remove(tmpHierarchy)
		return fmt.Errorf("write hierarchy: %w", err)
	}
	if err := os.Rename(tmpHierarchy, newHierarchyPath); err != nil {
		_ = os.Remove(tmpHierarchy)
		return fmt.Errorf("rename hierarchy: %w", err)
	}

	// Reload hierarchy in memory (reset so GetHierarchy re-reads from disk).
	m.mu.Lock()
	m.hierarchy = nil
	m.mu.Unlock()

	totalCities := 0
	totalRegions := 0
	for _, c := range hierarchy.Countries {
		totalRegions += len(c.Regions)
		for _, r := range c.Regions {
			totalCities += len(r.Cities)
		}
	}

	m.log.Printf("geo-update: completed — %d countries, %d regions, %d cities",
		len(hierarchy.Countries), totalRegions, totalCities)

	return nil
}

// downloadFile downloads a file from URL and saves it to path.
func (m *Manager) downloadFile(url, path string) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}

	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, resp.Body); err != nil {
		return err
	}
	return nil
}

// findFile recursively finds the first .dat file in dir.
func findFile(dir, ext string) (string, error) {
	var result string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.HasSuffix(strings.ToLower(info.Name()), ext) {
			if result == "" {
				result = path
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if result == "" {
		return "", fmt.Errorf("no file with extension %s found in %s", ext, dir)
	}
	return result, nil
}

// unzip extracts a zip file to destination directory.
func unzip(src, dest string) error {
	r, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()

	for _, f := range r.File {
		fpath := filepath.Join(dest, f.Name)
		if !strings.HasPrefix(fpath, filepath.Clean(dest)+string(os.PathSeparator)) {
			return fmt.Errorf("illegal file path: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(fpath, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(fpath), 0755); err != nil {
			return err
		}
		dstFile, err := os.OpenFile(fpath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.Mode())
		if err != nil {
			return err
		}
		srcFile, err := f.Open()
		if err != nil {
			dstFile.Close()
			return err
		}
		_, err = io.Copy(dstFile, srcFile)
		dstFile.Close()
		srcFile.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// buildHierarchyFromTSV builds the geo hierarchy from TSV files in dir.
// Reads country.tsv, region.tsv, city.tsv from the given directory.
func buildHierarchyFromTSV(dir string) (*GeoHierarchy, error) {
	// country_iso → country_id
	// country.tsv: id | iso | continent | name_ru | name_en | ...
	countryIDs := make(map[string]int)
	if err := readTSV(filepath.Join(dir, "country.tsv"), func(cols []string) {
		if len(cols) < 2 {
			return
		}
		countryID, _ := strconv.Atoi(cols[0])
		countryISO := cols[1]
		countryIDs[countryISO] = countryID
	}); err != nil {
		return nil, fmt.Errorf("country.tsv: %w", err)
	}

	// region_id → {country_iso, name_en, region_id}
	type regInfo struct {
		CountryISO string
		Name       string
		RegionID   int
	}
	regions := make(map[string]regInfo)

	if err := readTSV(filepath.Join(dir, "region.tsv"), func(cols []string) {
		if len(cols) < 5 {
			return
		}
		id := cols[0]
		countryISO := cols[2] // region.tsv: id, region_iso, country_iso, name_ru, name_en
		name := cols[4]       // name_en
		regionID, _ := strconv.Atoi(id)
		regions[id] = regInfo{CountryISO: countryISO, Name: name, RegionID: regionID}
	}); err != nil {
		return nil, fmt.Errorf("region.tsv: %w", err)
	}

	// Build hierarchy: country → region → set(cities)
	type citySet = map[string]struct{}
	hier := make(map[string]map[string]citySet)
	regionCityMap := make(map[string]map[string]int) // region_id → {city_name → city_id}

	if err := readTSV(filepath.Join(dir, "city.tsv"), func(cols []string) {
		if len(cols) < 4 {
			return
		}
		cityID, _ := strconv.Atoi(cols[0])
		regionID := cols[1]
		cityName := cols[3] // name_en (city.tsv: id, region_id, name_ru, name_en, lat, lng)

		reg, ok := regions[regionID]
		if !ok || cityName == "" {
			return
		}

		if hier[reg.CountryISO] == nil {
			hier[reg.CountryISO] = make(map[string]citySet)
		}
		if hier[reg.CountryISO][reg.Name] == nil {
			hier[reg.CountryISO][reg.Name] = make(citySet)
		}
		hier[reg.CountryISO][reg.Name][cityName] = struct{}{}

		// Store city ID mapping
		if regionCityMap[regionID] == nil {
			regionCityMap[regionID] = make(map[string]int)
		}
		regionCityMap[regionID][cityName] = cityID
	}); err != nil {
		return nil, fmt.Errorf("city.tsv: %w", err)
	}

	// Convert to sorted structure
	result := &GeoHierarchy{}
	for country, regs := range hier {
		c := GeoCountry{Country: country}
		for regName, cities := range regs {
			r := GeoRegion{Region: regName}
			for city := range cities {
				r.Cities = append(r.Cities, GeoCity{CityName: city})
			}
			sort.Slice(r.Cities, func(i, j int) bool {
				return r.Cities[i].CityName < r.Cities[j].CityName
			})
			c.Regions = append(c.Regions, r)
		}
		sort.Slice(c.Regions, func(i, j int) bool {
			return c.Regions[i].Region < c.Regions[j].Region
		})
		result.Countries = append(result.Countries, c)
	}
	sort.Slice(result.Countries, func(i, j int) bool {
		return result.Countries[i].Country < result.Countries[j].Country
	})

	// Assign IDs to regions and cities
	for ci, c := range result.Countries {
		countryISO := c.Country
		// Assign country ID
		if id, exists := countryIDs[countryISO]; exists {
			result.Countries[ci].CountryID = id
		}
		for ri, r := range c.Regions {
			// Find region ID from regions map
			for _, reg := range regions {
				if reg.CountryISO == countryISO && reg.Name == r.Region {
					result.Countries[ci].Regions[ri].RegionID = reg.RegionID
					break
				}
			}
			// Assign city IDs
			for _, reg := range regions {
				if reg.CountryISO == countryISO && reg.Name == r.Region {
					cityIDs, ok := regionCityMap[fmt.Sprintf("%d", reg.RegionID)]
					if ok {
						for ci2, city := range r.Cities {
							if id, exists := cityIDs[city.CityName]; exists {
								result.Countries[ci].Regions[ri].Cities[ci2].CityID = id
							}
						}
					}
				}
			}
		}
	}

	return result, nil
}

// readTSV reads a TSV file and calls fn for each row.
func readTSV(path string, fn func([]string)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	buf := make([]byte, 0, 64*1024)
	sc.Buffer(buf, 1024*1024)

	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		cols := strings.Split(line, "\t")
		fn(cols)
	}
	return sc.Err()
}
