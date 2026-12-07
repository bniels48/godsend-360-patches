// sources.go - download source catalogues: Internet Archive collections, Minerva pages and torrents, dlxbgame categories.
package app

import "regexp"

// IACollections maps platform key → list of IA collection identifiers.
var IACollections = map[string][]string{
	"xbox360": {
		"microsoft_xbox360_numberssymbols",
		"microsoft_xbox360_a_part1", "microsoft_xbox360_a_part2",
		"microsoft_xbox360_b_part1", "microsoft_xbox360_b_part2",
		"microsoft_xbox360_c_part1", "microsoft_xbox360_c_part2",
		"microsoft_xbox360_d_part1", "microsoft_xbox360_d_part2", "microsoft_xbox360_d_part3",
		"microsoft_xbox360_e",
		"microsoft_xbox360_f_part1", "microsoft_xbox360_f_part2",
		"microsoft_xbox360_g",
		"microsoft_xbox360_h",
		"microsoft_xbox360_i",
		"microsoft_xbox360_j",
		"microsoft_xbox360_k",
		"microsoft_xbox360_l",
		"microsoft_xbox360_m_part1", "microsoft_xbox360_m_part2",
		"microsoft_xbox360_n_part1", "microsoft_xbox360_n_part2",
		"microsoft_xbox360_o",
		"microsoft_xbox360_p",
		"microsoft_xbox360_q",
		"microsoft_xbox360_r",
		"microsoft_xbox360_s_part1", "microsoft_xbox360_s_part2",
		"microsoft_xbox360_t_part1", "microsoft_xbox360_t_part2",
		"microsoft_xbox360_u",
		"microsoft_xbox360_v",
		"microsoft_xbox360_w",
		"microsoft_xbox360_x_part1", "microsoft_xbox360_x_part2",
		"microsoft_xbox360_y",
		"microsoft_xbox360_z",
	},
	"xbox": {
		"microsoft_xbox_numberssymbols",
		"microsoft_xbox_a", "microsoft_xbox_b",
		"microsoft_xbox_c_part1", "microsoft_xbox_c_part2",
		"microsoft_xbox_d_part1", "microsoft_xbox_d_part2",
		"microsoft_xbox_e", "microsoft_xbox_f",
		"microsoft_xbox_g", "microsoft_xbox_h", "microsoft_xbox_i",
		"microsoft_xbox_j", "microsoft_xbox_k", "microsoft_xbox_l",
		"microsoft_xbox_m_part1", "microsoft_xbox_m_part2",
		"microsoft_xbox_n_part1", "microsoft_xbox_n_part2",
		"microsoft_xbox_o_part1", "microsoft_xbox_o_part2",
		"microsoft_xbox_p", "microsoft_xbox_q", "microsoft_xbox_r",
		"microsoft_xbox_s_part1", "microsoft_xbox_s_part2",
		"microsoft_xbox_t_part1", "microsoft_xbox_t_part2",
		"microsoft_xbox_u",
		"microsoft_xbox_v", "microsoft_xbox_w", "microsoft_xbox_x",
		"microsoft_xbox_y", "microsoft_xbox_z",
	},
	"digital": {
		"microsoft_xbox360_digital_part1",
		"microsoft_xbox360_digital_part2",
		"microsoft_xbox360_digital_part3",
		"microsoft_xbox360_digital_part4",
		"microsoft_xbox360_digital_part5",
		"microsoft_xbox360_digital_part6",
		"microsoft_xbox360_digital_part7",
	},
	"xbla": {
		"XBOX_360_XBLA",
	},
	"dlc": {
		"XBOX_360_DLC_1", "XBOX_360_DLC_2", "XBOX_360_DLC_3",
		"XBOX_360_DLC_4", "XBOX_360_DLC_5", "XBOX_360_DLC_6",
		"XBOX_360_XBLA_DLC",
		// Login-gated: per-game DLC packs as RAR files (Microsoft Xbox 360 -
		// Game Collection [DLC]). Needs an Internet Archive sign-in.
		"msx360gcdlc",
	},
	// Title updates (No-Intro set, "Game (Region) (vN).zip"). Login-gated:
	// needs an Internet Archive sign-in. Used by title update discovery as a
	// fallback to XboxUnity, matched by game name.
	"tu": {
		"microsoft_xbox360_title-updates",
	},
	"xblig": {
		"XBOX_360_XBLIG_1", "XBOX_360_XBLIG_2",
		"XBOX_360_XBLIG_3", "XBOX_360_XBLIG_4",
	},
	"games": {
		"XBOX_360_1", "XBOX_360_1_OTHER",
		"XBOX_360_2", "XBOX_360_3", "XBOX_360_4",
		"XBOX_360_5", "XBOX_360_6",
	},
}

// ── Minerva Archive Collection Map ────────────────────────────────────

// MinervaPageURLs maps platform key → single browse-page URL to scrape.
var MinervaPageURLs = map[string]string{
	"xbox360": MinervaBrowseBase + "Redump/Microsoft%20-%20Xbox%20360/",
	"xbox":    MinervaBrowseBase + "Redump/Microsoft%20-%20Xbox/",
	"digital": MinervaBrowseBase + "No-Intro/Microsoft%20-%20Xbox%20360%20(Digital)/",
	"xbla":    MinervaBrowseBase + "No-Intro/Microsoft%20-%20Xbox%20360%20(Digital)/",
	"dlc":     MinervaBrowseBase + "No-Intro/Microsoft%20-%20Xbox%20360%20(Digital)/",
	"xblig":   MinervaBrowseBase + "No-Intro/Microsoft%20-%20Xbox%20360%20(Digital)/",
	"games":   MinervaBrowseBase + "No-Intro/Non-Redump%20-%20Microsoft%20-%20Xbox%20360/",
}

// MinervaTagFilters: if non-empty, only filenames containing one of these
// substrings are kept. No-Intro mixes Xbox 360 (Digital) titles together in
// one collection; we partition them by filename tag.
//
// `dlc` accepts both `(Addon)` (the bulk No-Intro tag) and `(DLC)` (the
// newer alternative) so DLCs published under the `(DLC)` convention - about
// 4,690 entries as of the v0.3 dataset - show up in the Store's DLC tab.
// `(Addon for XBLA)` is a rare variant for XBLA-bound add-ons.
var MinervaTagFilters = map[string][]string{
	"xbla":  {"(XBLA)"},
	"dlc":   {"(Addon)", "(DLC)", "(Addon for XBLA)"},
	"xblig": {"(XBLIG)"},
}

// MinervaCacheSchema is the cache-file schema version. Bump this whenever the
// shape of MinervaPlatformCache changes or the filtering rules change in a
// way that invalidates older caches - on-disk caches with a different schema
// are rejected at load time and a rebuild is triggered.
const MinervaCacheSchema = 2

// MinervaTorrentURLs: the collection-level .torrent file for each platform.
var MinervaTorrentURLs = map[string]string{
	"xbox360": "https://minerva-archive.org/assets/Minerva_Myrient_v0.3/Minerva_Myrient%20-%20Redump%20-%20Microsoft%20-%20Xbox%20360.torrent",
	"xbox":    "https://minerva-archive.org/assets/Minerva_Myrient_v0.3/Minerva_Myrient%20-%20Redump%20-%20Microsoft%20-%20Xbox.torrent",
	"digital": "https://minerva-archive.org/assets/Minerva_Myrient_v0.3/Minerva_Myrient%20-%20No-Intro%20-%20Microsoft%20-%20Xbox%20360%20(Digital).torrent",
	"xbla":    "https://minerva-archive.org/assets/Minerva_Myrient_v0.3/Minerva_Myrient%20-%20No-Intro%20-%20Microsoft%20-%20Xbox%20360%20(Digital).torrent",
	"dlc":     "https://minerva-archive.org/assets/Minerva_Myrient_v0.3/Minerva_Myrient%20-%20No-Intro%20-%20Microsoft%20-%20Xbox%20360%20(Digital).torrent",
	"xblig":   "https://minerva-archive.org/assets/Minerva_Myrient_v0.3/Minerva_Myrient%20-%20No-Intro%20-%20Microsoft%20-%20Xbox%20360%20(Digital).torrent",
	"games":   "https://minerva-archive.org/assets/Minerva_Myrient_v0.3/Minerva_Myrient%20-%20No-Intro%20-%20Non-Redump%20-%20Microsoft%20-%20Xbox%20360.torrent",
}

// MinervaHrefRe extracts legacy href="/rom?name=…" links from Minerva browse pages.
// Minerva v0.3+ pages switched to /rom?id=… + data-name; keep this as a fallback.
var MinervaHrefRe = regexp.MustCompile(`href="(/rom\?name=[^"]+)"`)

// MinervaRomIDLinkRe extracts the properly-cased filename from
// href="/rom?id=…">File Name.zip</a> (preferred over data-name, which is lowercased).
var MinervaRomIDLinkRe = regexp.MustCompile(`(?i)href="/rom\?id=\d+"[^>]*>([^<]+\.(?:zip|7z|rar))</a>`)

// MinervaDataNameRe extracts data-name="file.zip" when the rom?id link text is missing.
var MinervaDataNameRe = regexp.MustCompile(`(?i)data-name="([^"]+\.(?:zip|7z|rar))"`)

// ── ROM Systems (EdgeEmu) ─────────────────────────────────────────────

// DlxbPlatforms maps a browse platform key to the scrape category it serves.
// "dlxb" is disc ISOs (GOD install), "dlxb_rgh" is Jtag/RGH (XEX install).
var DlxbPlatforms = map[string]string{
	"dlxb":     "iso",
	"dlxb_rgh": "rgh",
}

// DlxbCategoryIDs maps our category to the dlxbgame.com WordPress category id.
var DlxbCategoryIDs = map[string]int{
	"iso": 127,
	"rgh": 113,
}

// ── dlxbgame.com source ───────────────────────────────────────────────

const (
	// DlxbSiteURL is advertised throughout the app; the scrape is of this site.
	DlxbSiteURL = "https://dlxbgame.com/"
	// DlxbAPIURL is the WordPress REST endpoint the scraper pages through.
	DlxbAPIURL = "https://dlxbgame.com/wp-json/wp/v2/posts"
	// DlxbNotice is shown next to the source in the app and on the console.
	DlxbNotice = "GODsend 360 is not affiliated with dlxbgame.com. Visit https://dlxbgame.com/ directly to support the original owners of the content you download."
	// DlxbCacheSchema invalidates older on-disk scrapes when the shape changes.
	DlxbCacheSchema = 2
)
