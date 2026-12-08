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
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Hierarchy is the full hierarchy: countries → regions → cities.
type Hierarchy struct {
	Countries []Country `json:"countries"`
}

// Country represents a country with its regions.
type Country struct {
	CountryID   int       `json:"country_id"`
	Country     string    `json:"country"`
	Regions     []Region  `json:"regions,omitempty"`
}

// Region represents a region with its cities.
type Region struct {
	RegionID   int       `json:"region_id"`
	Region     string    `json:"region"`
	Cities     []City    `json:"cities,omitempty"`
}

// City represents a city with its ID.
type City struct {
	CityID   int    `json:"city_id"`
	CityName string `json:"city"`
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "Usage: %s <SxGeo_Info_dir>\n", os.Args[0])
		os.Exit(1)
	}

	infoDir := os.Args[1]
	outFile := filepath.Join(filepath.Dir(infoDir), "SxGeoCity_hierarchy.json")

	log.Printf("reading TSV files from %s", infoDir)
	hierarchy, err := buildFromTSV(infoDir)
	if err != nil {
		log.Fatalf("build: %v", err)
	}

	data, err := json.MarshalIndent(hierarchy, "", "  ")
	if err != nil {
		log.Fatalf("marshal: %v", err)
	}

	tmpFile := outFile + ".tmp"
	if err := os.WriteFile(tmpFile, data, 0644); err != nil {
		log.Fatalf("write: %v", err)
	}
	if err := os.Rename(tmpFile, outFile); err != nil {
		log.Fatalf("rename: %v", err)
	}

	totalCities := 0
	totalRegions := 0
	for _, c := range hierarchy.Countries {
		totalRegions += len(c.Regions)
		for _, r := range c.Regions {
			totalCities += len(r.Cities)
		}
	}

	log.Printf("saved to %s", outFile)
	log.Printf("%d countries, %d regions, %d cities",
		len(hierarchy.Countries), totalRegions, totalCities)
}

func buildFromTSV(dir string) (*Hierarchy, error) {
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
	result := &Hierarchy{}
	for country, regs := range hier {
		c := Country{Country: country}
		for regName, cities := range regs {
			r := Region{Region: regName}
			for city := range cities {
				r.Cities = append(r.Cities, City{CityName: city})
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

	// Assign IDs to countries, regions and cities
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
