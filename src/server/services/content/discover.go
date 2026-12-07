// discover.go - finding DLC and title updates in Minerva, Internet Archive and XboxUnity.
package content

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"godsend/app"
	"godsend/models"
	"godsend/services"
)

// DiscoverDLC fetches available DLC for a TitleID from Minerva and IA,
// merging with installed items from Xbox. Does NOT call XboxUnity.
func (s *Service) DiscoverDLC(titleID, gameName string, xboxIP, drive string) (*models.ContentManifest, error) {
	titleID = strings.ToUpper(titleID)
	manifest := &models.ContentManifest{
		TitleID:      titleID,
		GameName:     gameName,
		DLCs:         []models.ContentItem{},
		TitleUpdates: []models.ContentItem{},
	}

	var installed *models.InstalledContentReport
	if xboxIP != "" && drive != "" {
		scanned, err := s.ScanInstalledContent(xboxIP, drive, titleID)
		if err == nil {
			installed = scanned
		} else {
			s.App.Logf("CONTENT DISCOVER: installed scan error: %v", err)
		}
	}
	return s.discoverDLCWithInstalled(manifest, gameName, installed)
}

// DiscoverDLCWithInstalled merges a catalog lookup with an installed set the
// caller already has, instead of scanning the console for it. Callers that
// keep their own index of what is installed use this so a catalog lookup
// never has to wait for the console's FTP lock.
func (s *Service) DiscoverDLCWithInstalled(titleID, gameName string, installed *models.InstalledContentReport) (*models.ContentManifest, error) {
	titleID = strings.ToUpper(titleID)
	manifest := &models.ContentManifest{
		TitleID:      titleID,
		GameName:     gameName,
		DLCs:         []models.ContentItem{},
		TitleUpdates: []models.ContentItem{},
	}
	return s.discoverDLCWithInstalled(manifest, gameName, installed)
}

func (s *Service) discoverDLCWithInstalled(manifest *models.ContentManifest, gameName string, installed *models.InstalledContentReport) (*models.ContentManifest, error) {
	titleID := manifest.TitleID
	if installed != nil {
		manifest.DLCs = append(manifest.DLCs, installed.DLCs...)
		manifest.TitleUpdates = append(manifest.TitleUpdates, installed.TitleUpdates...)
		s.App.Logf("CONTENT DISCOVER: installed set has %d DLC, %d TU", len(installed.DLCs), len(installed.TitleUpdates))
	}

	// Search IA + Minerva for DLC only (no XboxUnity).
	s.App.Logf("CONTENT DISCOVER: starting Minerva scan for %s", gameName)
	candidates := s.discoverFromMinerva(gameName, titleID)
	s.App.Logf("CONTENT DISCOVER: Minerva returned %d items", len(candidates))
	candidates = append(candidates, s.discoverFromIA(gameName, titleID)...)
	s.App.Logf("CONTENT DISCOVER: %d candidates from Minerva+IA", len(candidates))

	for _, it := range candidates {
		if isTitleUpdateEntry(it.DisplayName) {
			if !s.containsTU(manifest.TitleUpdates, it) {
				manifest.TitleUpdates = append(manifest.TitleUpdates, it)
			}
		} else {
			if !s.containsDLC(manifest.DLCs, it) {
				manifest.DLCs = append(manifest.DLCs, it)
			}
		}
	}
	s.App.Logf("CONTENT DISCOVER: final manifest %d DLC, %d TU", len(manifest.DLCs), len(manifest.TitleUpdates))

	// Keep the highest TU version information for display.
	s.normalizeTUVersions(manifest.TitleUpdates)

	return manifest, nil
}

// DiscoverTitleUpdates fetches available Title Updates for a TitleID from XboxUnity.
// Returns only TUs, not DLC.
func (s *Service) DiscoverTitleUpdates(titleID string, gameNames ...string) []models.ContentItem {
	titleID = strings.ToUpper(titleID)
	var tus []models.ContentItem

	// XboxUnity API call (can be slow, so it’s separate from DLC loading)
	tus = append(tus, s.discoverFromXboxUnity(titleID)...)

	// Also check Minerva/IA for any TU entries they might have
	// (some games have TUs in the dlc/digital collections)
	tus = append(tus, s.discoverFromMinerva("", titleID)...)
	tus = append(tus, s.discoverFromIA("", titleID)...)
	tus = append(tus, s.discoverTUsFromIA(titleID, append(gameNames, services.LookupTitleName(titleID))...)...)

	// Deduplicate
	deduped := make([]models.ContentItem, 0)
	seen := make(map[string]bool)
	for _, tu := range tus {
		key := tu.FileName
		if key == "" {
			key = tu.DisplayName + ":" + tu.SourceURL
		}
		if !seen[key] {
			seen[key] = true
			deduped = append(deduped, tu)
		}
	}

	s.App.Logf("CONTENT TU: %d title updates for %s", len(deduped), titleID)
	return deduped
}

// ============================================================
// Source helpers
// ============================================================

// isTUContentType reports whether ct is the title update content type.
//
// Title updates are 000B0000. 00005000 is the Original Xbox game type - the
// ISO converter in utils/iso2god.go uses it for exactly that - and treating it
// as a TU sent every XboxUnity download to a folder the console does not load
// updates from, while listing real Original Xbox games as title updates.
func isTUContentType(ct string) bool {
	return strings.EqualFold(ct, "000b0000")
}

func (s *Service) containsTU(list []models.ContentItem, candidate models.ContentItem) bool {
	for _, it := range list {
		// Exact file-name match (works when both sides have a known filename).
		if candidate.FileName != "" && strings.EqualFold(it.FileName, candidate.FileName) {
			return true
		}
		// Display-name match (useful for TUs with versioned names).
		if candidate.DisplayName != "" && strings.EqualFold(it.DisplayName, candidate.DisplayName) {
			return true
		}
		// Source URL match - strongest identifier when both sides know the origin.
		if candidate.SourceURL != "" && strings.EqualFold(it.SourceURL, candidate.SourceURL) {
			return true
		}
		// Weak dedup: if the same TU version is already installed for this
		// TitleID, treat the discovered item as a likely duplicate.
		// We compare using isTUContentType so 00005000 and 000b0000 are treated
		// as equivalent - the file header may report one while the candidate guesses the other.
		if it.Installed && isTUContentType(it.ContentType) && isTUContentType(candidate.ContentType) && it.TitleID == candidate.TitleID && it.Version == candidate.Version {
			return true
		}
	}
	return false
}

func (s *Service) containsDLC(list []models.ContentItem, candidate models.ContentItem) bool {
	for _, it := range list {
		// Exact file-name match.
		if candidate.FileName != "" && strings.EqualFold(it.FileName, candidate.FileName) {
			return true
		}
		// Display-name match (rare for DLC because installed names are generic,
		// but catches cases where a custom INI or previous scan set a real name).
		if candidate.DisplayName != "" && strings.EqualFold(it.DisplayName, candidate.DisplayName) {
			return true
		}
		// Source URL match - strongest identifier when both sides know the origin.
		if candidate.SourceURL != "" && strings.EqualFold(it.SourceURL, candidate.SourceURL) {
			return true
		}
		// (Per-content-type weak dedup intentionally removed: Xbox 360 bundles
		// every DLC for a title into one 00000002 folder, so the old rule
		// "any installed DLC of the same content type = duplicate" hid every
		// Minerva/IA candidate the moment a single DLC was installed. Each
		// installed file now gets its own row from the scan, so accurate
		// dedup happens at the filename / display-name / source-url level.)
	}
	return false
}

// isTitleUpdateEntry returns true when the raw title name looks like a TU.
func isTitleUpdateEntry(name string) bool {
	lower := strings.ToLower(name)
	return strings.Contains(lower, "title update") || strings.Contains(lower, "tu ") || strings.Contains(lower, " (tu)") || strings.Contains(lower, "(title update)") || strings.Contains(lower, "title-update") || strings.Contains(lower, "data for tu") || strings.Contains(lower, "title update-ban")
}

// normalizeTUVersions detects version numbers from TU filenames and
// populates the Version / DisplayName fields for sorting.
func (s *Service) normalizeTUVersions(tus []models.ContentItem) {
	for i := range tus {
		v := extractTUVersion(tus[i].DisplayName)
		tus[i].Version = v
		if v > 0 {
			tus[i].DisplayName = fmt.Sprintf("Title Update v%d", v)
		}
	}
	// No Active stamping here: the FTP scan derives Active from the
	// `.disabled` suffix, which is the ground truth for what the console
	// actually loads. Marking the highest-version row active from a merged
	// installed+candidate list used to flip "Active" onto a TU that isn't
	// even installed.
}

func extractTUVersion(name string) int {
	lower := strings.ToLower(name)
	// "Title Update v1", "TU 2", "(v3)" and similar, by a plain string scan.
	best := math.MaxInt
	bestVer := 0
	if idx := strings.Index(lower, "title update v"); idx >= 0 {
		start := idx + len("title update v")
		numStr := ""
		for i := start; i < len(lower) && (lower[i] >= '0' && lower[i] <= '9'); i++ {
			numStr += string(lower[i])
		}
		if v, err := strconv.Atoi(numStr); err == nil && v > 0 && v < best {
			best = v
			bestVer = v
		}
	}
	if idx := strings.Index(lower, "(v"); idx >= 0 {
		start := idx + 2
		numStr := ""
		for i := start; i < len(lower) && (lower[i] >= '0' && lower[i] <= '9'); i++ {
			numStr += string(lower[i])
		}
		if v, err := strconv.Atoi(numStr); err == nil && v > 0 && v < best {
			best = v
			bestVer = v
		}
	}
	if idx := strings.Index(lower, "tu "); idx >= 0 {
		start := idx + 3
		numStr := ""
		for i := start; i < len(lower) && (lower[i] >= '0' && lower[i] <= '9'); i++ {
			numStr += string(lower[i])
		}
		if v, err := strconv.Atoi(numStr); err == nil && v > 0 && v < best {
			best = v
			bestVer = v
		}
	}
	// Names like `545408A7_TU27_0C48794E.bin` (the exact name GODSend uploads
	// for XboxUnity TUs), Horizon-style `TU27…`, or `tu_27…` - every "tu"
	// occurrence followed by a digit run that ends at a separator or the end
	// of the name. The end-boundary keeps hex title IDs out of the number
	// (`TU_4D5307D8` must not parse as v4), the cap keeps junk like a
	// concatenated hash out (real TU versions are small).
	if bestVer == 0 {
		for idx := strings.Index(lower, "tu"); idx >= 0; {
			start := idx + 2
			for start < len(lower) && (lower[start] == '_' || lower[start] == '-' || lower[start] == ' ') {
				start++
			}
			end := start
			for end < len(lower) && lower[end] >= '0' && lower[end] <= '9' {
				end++
			}
			if end > start && (end == len(lower) ||
				lower[end] == '_' || lower[end] == '-' || lower[end] == '.' || lower[end] == ' ') {
				if v, err := strconv.Atoi(lower[start:end]); err == nil && v > 0 && v < 1000 && v > bestVer {
					bestVer = v
				}
			}
			next := strings.Index(lower[idx+2:], "tu")
			if next < 0 {
				break
			}
			idx = idx + 2 + next
		}
	}
	return bestVer
}

// ============================================================
//  Minerva Archive discovery
// ============================================================

func (s *Service) discoverFromMinerva(gameName, titleID string) []models.ContentItem {
	var items []models.ContentItem
	searchLower := strings.ToLower(gameName)

	// Copy data under lock to avoid holding locks during iteration
	s.App.MinervaGameCacheMu.RLock()
	minervaCache := make(map[string][]string)
	for k, v := range s.App.MinervaGameCache {
		minervaCache[k] = append([]string(nil), v...)
	}
	s.App.MinervaGameCacheMu.RUnlock()

	s.App.MinervaEntryMapMu.RLock()
	entryMap := make(map[string]models.MinervaEntry)
	for k, v := range s.App.MinervaEntryMap {
		entryMap[k] = v
	}
	s.App.MinervaEntryMapMu.RUnlock()

	for _, platform := range []string{"dlc", "xbla", "digital", "xblig", "games"} {
		games, ok := minervaCache[platform]
		if !ok {
			continue
		}
		for _, g := range games {
			lower := strings.ToLower(g)
			entry, ok := entryMap[lower]
			if !ok {
				continue
			}
			// Scene-style DLC packs ("Alan.Wake.DLC.RF.X360-ZTM") are matched and
			// shown by their game name, not the dotted release name.
			display, matchName := g, lower
			if game, tag, isScene := sceneDLCName(g); isScene {
				display = game + " - DLC pack"
				if tag != "" {
					display += " (" + tag + ")"
				}
				matchName = strings.ToLower(game)
			}
			if !s.matchesGameName(matchName, searchLower, titleID) {
				continue
			}
			items = append(items, models.ContentItem{
				TitleID:     strings.ToUpper(titleID),
				ContentType: guessContentTypeFromName(g),
				DisplayName: display,
				FileName:    entry.FileName,
				Source:      "minerva",
				SourceURL:   entry.PathParam,
				Installed:   false,
			})
		}
	}
	return items
}

// ============================================================
//  Internet Archive discovery
// ============================================================

func (s *Service) discoverFromIA(gameName, titleID string) []models.ContentItem {
	var items []models.ContentItem
	searchLower := strings.ToLower(gameName)

	// Copy data under lock, then iterate without holding locks
	s.App.IAGameCacheMu.RLock()
	iaCache := make(map[string][]string)
	for k, v := range s.App.IAGameCache {
		iaCache[k] = append([]string(nil), v...)
	}
	s.App.IAGameCacheMu.RUnlock()

	s.App.GameEntryMapMu.RLock()
	entryMap := make(map[string]models.IAGameEntry)
	for k, v := range s.App.GameEntryMap {
		entryMap[k] = v
	}
	s.App.GameEntryMapMu.RUnlock()

	for _, platform := range []string{"dlc", "xbla", "digital", "xblig", "games"} {
		games, ok := iaCache[platform]
		if !ok {
			continue
		}
		for _, g := range games {
			lower := strings.ToLower(g)
			if !s.matchesGameName(lower, searchLower, titleID) {
				continue
			}
			entry, ok := entryMap[lower]
			if !ok {
				continue
			}
			items = append(items, models.ContentItem{
				TitleID:     strings.ToUpper(titleID),
				ContentType: guessContentTypeFromName(g),
				DisplayName: g,
				FileName:    entry.FileName,
				Source:      "ia",
				SourceURL:   app.IADownloadBase + entry.CollectionID + "/" + entry.FileName,
				Installed:   false,
			})
		}
	}
	return items
}

// tuNameNormalizer reduces a title to lowercase words so "Call of Duty:
// Modern Warfare 3" and "Call of Duty - Modern Warfare 3 (USA) (v2)" compare
// equal: the part before the first " (" with punctuation dropped.
var tuNameNonWord = regexp.MustCompile(`[^a-z0-9]+`)

func tuNameKey(name string) string {
	base := strings.ToLower(strings.SplitN(name, " (", 2)[0])
	base = strings.ReplaceAll(base, "&", " and ")
	return strings.TrimSpace(tuNameNonWord.ReplaceAllString(base, " "))
}

// tuNameMatches compares normalised names on whole words: equal, or one
// ending with the other ("call of duty modern warfare 2" and XboxUnity's
// "modern warfare 2"). Halo 3 does not match Halo 3: ODST, which ends in
// "odst".
func tuNameMatches(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasSuffix(a, " "+b) || strings.HasSuffix(b, " "+a)
}

// discoverTUsFromIA lists title updates from the Internet Archive No-Intro
// set (IA platform "tu"). Its file names carry no title ID, so it matches on
// the game's names (the caller's, such as Aurora's, plus the title ID
// lookup). The archive install path reads each package's header, so the
// folder it lands in comes from the file, not from this match.
func (s *Service) discoverTUsFromIA(titleID string, gameNames ...string) []models.ContentItem {
	var wants []string
	for _, n := range gameNames {
		if k := tuNameKey(n); k != "" {
			wants = append(wants, k)
		}
	}
	if len(wants) == 0 {
		return nil
	}
	s.App.IAGameCacheMu.RLock()
	names := append([]string(nil), s.App.IAGameCache["tu"]...)
	s.App.IAGameCacheMu.RUnlock()

	var items []models.ContentItem
	for _, name := range names {
		key := tuNameKey(name)
		matched := false
		for _, w := range wants {
			if tuNameMatches(key, w) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		s.App.GameEntryMapMu.RLock()
		entry, ok := s.App.GameEntryMap[strings.ToLower(name)]
		s.App.GameEntryMapMu.RUnlock()
		if !ok {
			continue
		}
		items = append(items, models.ContentItem{
			TitleID:     strings.ToUpper(titleID),
			ContentType: "000B0000",
			DisplayName: name,
			FileName:    entry.FileName,
			Source:      "ia",
			SourceURL:   app.IADownloadBase + entry.CollectionID + "/" + entry.FileName,
		})
	}
	return items
}

// ============================================================
//  XboxUnity Title Update discovery
// ============================================================

func (s *Service) discoverFromXboxUnity(titleID string) []models.ContentItem {
	var items []models.ContentItem
	apiURL := "http://xboxunity.net/Resources/Lib/TitleUpdateInfo.php?titleid=" + strings.ToUpper(titleID)
	client := &http.Client{Timeout: 10 * time.Second}
	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		s.App.Logf("XboxUnity TU: request build error: %v", err)
		return items
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := client.Do(req)
	if err != nil {
		s.App.Logf("XboxUnity TU: request failed for %s: %v", titleID, err)
		return items
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		s.App.Logf("XboxUnity TU: HTTP %d for %s", resp.StatusCode, titleID)
		return items
	}

	var result struct {
		Type     int `json:"Type"`
		MediaIDS []struct {
			MediaID string `json:"MediaID"`
			Updates []struct {
				TitleUpdateID string `json:"TitleUpdateID"`
				Version       string `json:"Version"`
				Hash          string `json:"hash"`
				Size          string `json:"Size"`
				UploadDate    string `json:"UploadDate"`
				Name          string `json:"Name"`
				BaseVersion   string `json:"BaseVersion"`
			} `json:"Updates"`
			Count int `json:"Count"`
		} `json:"MediaIDS"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		s.App.Logf("XboxUnity TU: JSON decode error for %s: %v", titleID, err)
		return items
	}

	for _, media := range result.MediaIDS {
		for _, u := range media.Updates {
			ver, _ := strconv.Atoi(u.Version)
			size, _ := strconv.ParseInt(u.Size, 10, 64)
			size *= 1024 // Size is in KB
			items = append(items, models.ContentItem{
				TitleID:     strings.ToUpper(titleID),
				ContentType: "000B0000",
				DisplayName: fmt.Sprintf("Title Update v%s", u.Version),
				FileName:    fmt.Sprintf("%s_TU%s_%s.bin", strings.ToUpper(titleID), u.Version, media.MediaID),
				Source:      "xboxunity",
				SourceURL:   fmt.Sprintf("http://xboxunity.net/Resources/Lib/TitleUpdate.php?tuid=%s", u.TitleUpdateID),
				Size:        size,
				Version:     ver,
				Installed:   false,
			})
		}
	}
	s.App.Logf("XboxUnity TU: found %d updates for %s", len(items), titleID)
	return items
}

// ============================================================
//  Matching helpers
// ============================================================

func (s *Service) matchesGameName(candidateNameLower, searchNameLower, titleID string) bool {
	if searchNameLower != "" {
		if strings.Contains(candidateNameLower, searchNameLower) {
			return true
		}
		// Fuzzy: strip parenthetical suffixes and compare bases
		candidateBase := strings.ToLower(strings.Split(candidateNameLower, " (")[0])
		searchBase := strings.ToLower(strings.Split(searchNameLower, " (")[0])
		if candidateBase == searchBase {
			return true
		}
	}
	// Also allow matching by TitleID if it appears in the filename.
	// This is rarer but useful for games with very different naming.
	if titleID != "" && strings.Contains(strings.ToUpper(candidateNameLower), titleID) {
		return true
	}
	return false
}

var sceneDLCRe = regexp.MustCompile(`^(.+)\.DLC\.([A-Za-z]{2,4})\.(?:X360|XBLA)-[A-Za-z0-9]+$`)

// sceneDLCName turns a release name such as "Alan.Wake.DLC.RF.X360-ZTM" into
// the game name ("Alan Wake") and a region tag worth showing ("" for RF,
// region free). ok is false for names that do not follow the pattern.
func sceneDLCName(name string) (game, tag string, ok bool) {
	m := sceneDLCRe.FindStringSubmatch(name)
	if m == nil {
		return "", "", false
	}
	game = strings.TrimSpace(strings.ReplaceAll(m[1], ".", " "))
	if !strings.EqualFold(m[2], "RF") {
		tag = strings.ToUpper(m[2])
	}
	return game, tag, game != ""
}

func isArchiveFileName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".rar", ".zip", ".7z":
		return true
	}
	return false
}

func guessContentTypeFromName(name string) string {
	lower := strings.ToLower(name)
	if isTitleUpdateEntry(name) {
		return "000B0000"
	}
	if strings.Contains(lower, "(xbla)") || strings.Contains(lower, "arcade") {
		return "00001000"
	}
	if strings.Contains(lower, "(xblig)") || strings.Contains(lower, "indie") {
		return "00002000"
	}
	if strings.Contains(lower, "(digital)") || strings.Contains(lower, "world) (v") {
		return "00000002"
	}
	return "00000002" // default DLC / add-on
}
