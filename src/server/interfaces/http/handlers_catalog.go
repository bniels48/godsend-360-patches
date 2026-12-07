// handlers_catalog.go - /browse and the catalog cache status/refresh routes.
package http

import (
	"encoding/json"
	"fmt"
	stdhttp "net/http"
	"strings"
	"sync/atomic"

	"godsend/app"
	"godsend/infrastructure/helpers"
)

func (d *Deps) handleBrowse(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	platform := r.URL.Query().Get("platform")
	source := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source"))) // "minerva", "ia", or "" (merged)
	d.App.Logf("BROWSE: platform=%s source=%s", platform, source)

	// ROM platforms - served from edgeemu.net scrape cache
	if strings.HasPrefix(platform, "rom_") {
		sysid := strings.TrimPrefix(platform, "rom_")
		if _, ok := app.ROMSystems[sysid]; !ok {
			jsonError(w, 400, "Unknown ROM system: "+sysid)
			return
		}
		d.App.ROMGameCacheMu.RLock()
		cached := d.App.ROMGameCache[sysid]
		d.App.ROMGameCacheMu.RUnlock()
		if len(cached) > 0 {
			d.App.Logf("BROWSE: Serving %d cached ROMs for %s", len(cached), app.ROMSystems[sysid].Name)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte(strings.Join(cached, "|")))
			return
		}
		go d.ROM.Build(sysid)
		s := d.IA.GetBuildState(platform)
		loaded := atomic.LoadInt32(&s.Loaded)
		total := atomic.LoadInt32(&s.Total)
		if total == 0 {
			total = 1
		}
		d.App.Logf("BROWSE: ROM cache building for %s", sysid)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "__IA_LOADING__:%d/%d", loaded, total)
		return
	}

	// dlxbgame.com platforms - served from the bundled/refreshed scrape
	if _, ok := app.DlxbPlatforms[platform]; ok {
		games := d.Dlxb.Games(platform)
		if len(games) > 0 {
			d.App.Logf("BROWSE: Serving %d dlxbgame titles for %s (%s)", len(games), platform, app.DlxbSiteURL)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte(strings.Join(games, "|")))
			return
		}
		go d.Dlxb.Build()
		d.App.Logf("BROWSE: dlxbgame list building for %s", platform)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "__IA_LOADING__:0/1")
		return
	}

	// Local - scan Transfer folder immediately, no IA needed
	if platform == "local" {
		games := d.Local.ScanTransferFolder()
		d.App.Logf("BROWSE: %d local ISOs found", len(games))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte(strings.Join(games, "|")))
		return
	}

	// Source-specific browse - return only the requested source's list.
	d.App.MinervaGameCacheMu.RLock()
	minervaCached := d.App.MinervaGameCache[platform]
	d.App.MinervaGameCacheMu.RUnlock()

	d.App.IAGameCacheMu.RLock()
	iaCached := d.App.IAGameCache[platform]
	d.App.IAGameCacheMu.RUnlock()

	if source == "minerva" {
		if len(minervaCached) > 0 {
			decoded := make([]string, len(minervaCached))
			for i, g := range minervaCached {
				decoded[i] = helpers.DecodeMinervaName(g)
			}
			d.App.Logf("BROWSE: Serving %d Minerva games for %s", len(decoded), platform)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte(strings.Join(decoded, "|")))
			return
		}
		go d.Minerva.Build(platform)
		d.App.Logf("BROWSE: Minerva cache building for %s", platform)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "__IA_LOADING__:0/1")
		return
	}

	if source == "ia" {
		if len(iaCached) > 0 {
			d.App.Logf("BROWSE: Serving %d IA games for %s", len(iaCached), platform)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte(strings.Join(iaCached, "|")))
			return
		}
		go d.IA.Build(platform)
		s := d.IA.GetBuildState(platform)
		loaded := atomic.LoadInt32(&s.Loaded)
		total := atomic.LoadInt32(&s.Total)
		if total == 0 {
			total = int32(len(app.IACollections[platform]))
		}
		d.App.Logf("BROWSE: IA cache building for %s %d/%d", platform, loaded, total)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "__IA_LOADING__:%d/%d", loaded, total)
		return
	}

	// No source specified - merged fallback (backward compat).
	if len(minervaCached) > 0 || len(iaCached) > 0 {
		seen := make(map[string]bool, len(minervaCached)+len(iaCached))
		merged := make([]string, 0, len(minervaCached)+len(iaCached))
		for _, g := range minervaCached {
			key := strings.ToLower(helpers.DecodeMinervaName(g))
			if !seen[key] {
				seen[key] = true
				merged = append(merged, helpers.DecodeMinervaName(g))
			}
		}
		for _, g := range iaCached {
			key := strings.ToLower(g)
			if !seen[key] {
				seen[key] = true
				merged = append(merged, g)
			}
		}
		d.App.Logf("BROWSE: Serving %d merged games for %s (%d Minerva, %d IA)", len(merged), platform, len(minervaCached), len(iaCached))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte(strings.Join(merged, "|")))
		return
	}

	// Nothing ready yet - trigger both builds and return a loading marker.
	go d.IA.Build(platform)
	go d.Minerva.Build(platform)

	s := d.IA.GetBuildState(platform)
	loaded := atomic.LoadInt32(&s.Loaded)
	total := atomic.LoadInt32(&s.Total)
	if total == 0 {
		total = int32(len(app.IACollections[platform]))
	}
	d.App.Logf("BROWSE: %s cache building %d/%d", platform, loaded, total)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "__IA_LOADING__:%d/%d", loaded, total)
}

func (d *Deps) handleCacheStatus(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	type platformStatus struct {
		State  string `json:"state"`
		Loaded int32  `json:"loaded"`
		Total  int32  `json:"total"`
		Games  int    `json:"games"`
		Alive  int    `json:"alive,omitempty"`
		Dead   int    `json:"dead,omitempty"`
	}
	result := map[string]platformStatus{}

	if st := d.Dlxb.GetBuildState("all"); st != nil {
		d.App.DlxbBuildStatesMu.Lock()
		state := st.State
		loaded := atomic.LoadInt32(&st.Loaded)
		total := atomic.LoadInt32(&st.Total)
		d.App.DlxbBuildStatesMu.Unlock()
		d.App.DlxbMu.RLock()
		count := len(d.App.DlxbGames["iso"]) + len(d.App.DlxbGames["rgh"])
		alive, dead := 0, 0
		for _, e := range d.App.DlxbEntries {
			for _, l := range e.Links {
				switch l.Status {
				case "alive":
					alive++
				case "dead":
					dead++
				}
			}
		}
		d.App.DlxbMu.RUnlock()
		result["dlxb"] = platformStatus{
			State:  state,
			Loaded: loaded,
			Total:  total,
			Games:  count,
			Alive:  alive,
			Dead:   dead,
		}
	}

	d.App.BuildStatesMu.Lock()
	for p, s := range d.App.BuildStates {
		d.App.IAGameCacheMu.RLock()
		count := len(d.App.IAGameCache[p])
		d.App.IAGameCacheMu.RUnlock()
		result[p] = platformStatus{
			State:  s.State,
			Loaded: atomic.LoadInt32(&s.Loaded),
			Total:  atomic.LoadInt32(&s.Total),
			Games:  count,
		}
	}
	d.App.BuildStatesMu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// handleCacheRefresh triggers a fresh rebuild for one platform or all platforms.
func (d *Deps) handleCacheRefresh(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	platform := r.URL.Query().Get("platform")

	if platform == "" || platform == "all" {
		d.App.Logf("CACHE REFRESH: all IA + Minerva + dlxb platforms requested")
		for p := range app.IACollections {
			go d.IA.Build(p)
		}
		for p := range app.MinervaPageURLs {
			go d.Minerva.Build(p)
		}
		go d.Dlxb.Build()
		// Also refresh any ROM system that already has a cache on disk
		var romRefreshed []string
		d.App.ROMGameCacheMu.RLock()
		for sysid := range app.ROMSystems {
			if len(d.App.ROMGameCache[sysid]) > 0 {
				romRefreshed = append(romRefreshed, sysid)
			}
		}
		d.App.ROMGameCacheMu.RUnlock()
		for _, sysid := range romRefreshed {
			go d.ROM.Build(sysid)
		}
		d.App.Logf("CACHE REFRESH: %d previously-used ROM systems queued", len(romRefreshed))
		jsonSuccess(w, map[string]string{"status": "refreshing", "platforms": "all"})
		return
	}

	if _, ok := app.DlxbPlatforms[platform]; ok {
		d.App.Logf("CACHE REFRESH: dlxbgame.com (whole site)")
		go d.Dlxb.Build()
		jsonSuccess(w, map[string]string{"status": "refreshing", "platform": platform})
		return
	}

	if strings.HasPrefix(platform, "minerva_") {
		p := strings.TrimPrefix(platform, "minerva_")
		if _, ok := app.MinervaPageURLs[p]; !ok {
			jsonError(w, 400, "Unknown Minerva platform: "+p)
			return
		}
		d.App.Logf("CACHE REFRESH: Minerva %s", p)
		go d.Minerva.Build(p)
		jsonSuccess(w, map[string]string{"status": "refreshing", "platform": platform})
		return
	}

	if strings.HasPrefix(platform, "rom_") {
		sysid := strings.TrimPrefix(platform, "rom_")
		if _, ok := app.ROMSystems[sysid]; !ok {
			jsonError(w, 400, "Unknown ROM system: "+sysid)
			return
		}
		d.App.Logf("CACHE REFRESH: ROM system %s", sysid)
		go d.ROM.Build(sysid)
		jsonSuccess(w, map[string]string{"status": "refreshing", "platform": platform})
		return
	}

	if _, ok := app.IACollections[platform]; !ok {
		jsonError(w, 400, "Unknown platform: "+platform)
		return
	}
	d.App.Logf("CACHE REFRESH: %s (IA + Minerva)", platform)
	go d.IA.Build(platform)
	go d.Minerva.Build(platform)
	jsonSuccess(w, map[string]string{"status": "refreshing", "platform": platform})
}
