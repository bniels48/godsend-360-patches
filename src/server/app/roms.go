// roms.go - ROM system definitions (EdgeEmu ids, RetroArch folders).
package app

import "godsend/models"

// ROMSystems maps sysid → ROMSystem metadata.
var ROMSystems = map[string]models.ROMSystem{
	// Atari
	"a2600":    {Name: "Atari - 2600", BrowseURL: "https://edgeemu.net/browse/atari-2600", Folder: "A2600"},
	"a5200":    {Name: "Atari - 5200", BrowseURL: "https://edgeemu.net/browse/atari-5200", Folder: "A5200"},
	"a7800":    {Name: "Atari - 7800", BrowseURL: "https://edgeemu.net/browse/atari-7800", Folder: "A7800"},
	"jaguar":   {Name: "Atari - Jaguar", BrowseURL: "https://edgeemu.net/browse/atari-jaguar", Folder: "JAG"},
	"jaguarcd": {Name: "Atari - Jaguar CD", BrowseURL: "https://edgeemu.net/browse/atari-jaguar-cd", Folder: "JAGCD"},
	"lynx":     {Name: "Atari - Lynx", BrowseURL: "https://edgeemu.net/browse/atari-lynx", Folder: "LYNX"},
	"st":       {Name: "Atari - ST", BrowseURL: "https://edgeemu.net/browse/atari-st", Folder: "ST"},
	// Bandai
	"ws": {Name: "Bandai - WonderSwan", BrowseURL: "https://edgeemu.net/browse/bandai-wonderswan", Folder: "WS"},
	// Coleco
	"coleco": {Name: "Coleco - ColecoVision", BrowseURL: "https://edgeemu.net/browse/colecovision", Folder: "COLECO"},
	// Commodore
	"c64":       {Name: "Commodore - 64", BrowseURL: "https://edgeemu.net/browse/commodore-64", Folder: "C64"},
	"amiga":     {Name: "Commodore - Amiga", BrowseURL: "https://edgeemu.net/browse/commodore-amiga", Folder: "AMIGA"},
	"amigacd":   {Name: "Commodore - Amiga CD", BrowseURL: "https://edgeemu.net/browse/commodore-amiga-cd", Folder: "AMIGACD"},
	"amigacd32": {Name: "Commodore - Amiga CD32", BrowseURL: "https://edgeemu.net/browse/commodore-amiga-cd32", Folder: "AMIGACD32"},
	"plus4":     {Name: "Commodore - Plus/4", BrowseURL: "https://edgeemu.net/browse/commodore-plus-4", Folder: "PLUS4"},
	"vic20":     {Name: "Commodore - VIC-20", BrowseURL: "https://edgeemu.net/browse/commodore-vic-20", Folder: "VIC20"},
	// Fairchild
	"channelf": {Name: "Fairchild - Channel F", BrowseURL: "https://edgeemu.net/browse/fairchild-channel-f", Folder: "CHANNELF"},
	// GCE
	"vectrex": {Name: "GCE - Vectrex", BrowseURL: "https://edgeemu.net/browse/gce-vectrex", Folder: "VECTREX"},
	// Microsoft
	"msx": {Name: "Microsoft - MSX / MSX2", BrowseURL: "https://edgeemu.net/browse/microsoft-msx", Folder: "MSX"},
	// NEC
	"pcecd": {Name: "NEC - PC Engine CD / TurboGrafx CD", BrowseURL: "https://edgeemu.net/browse/nec-pc-engine-cd-turbografx-cd", Folder: "PCECD"},
	"sgx":   {Name: "NEC - PC Engine SuperGrafx", BrowseURL: "https://edgeemu.net/browse/nec-pc-engine-supergrafx", Folder: "SGX"},
	"pce":   {Name: "NEC - PC Engine / TurboGrafx 16", BrowseURL: "https://edgeemu.net/browse/nec-pc-engine-turbografx-16", Folder: "PCE"},
	// Nintendo
	"nds":  {Name: "Nintendo - DS", BrowseURL: "https://edgeemu.net/browse/nintendo-ds", Folder: "NDS"},
	"fds":  {Name: "Nintendo - Famicom Disk System", BrowseURL: "https://edgeemu.net/browse/nintendo-fds", Folder: "FDS"},
	"gb":   {Name: "Nintendo - Game Boy", BrowseURL: "https://edgeemu.net/browse/nintendo-gameboy", Folder: "GB"},
	"gba":  {Name: "Nintendo - Game Boy Advance", BrowseURL: "https://edgeemu.net/browse/nintendo-gameboy-advance", Folder: "GBA"},
	"gbc":  {Name: "Nintendo - Game Boy Color", BrowseURL: "https://edgeemu.net/browse/nintendo-gameboy-color", Folder: "GBC"},
	"gc":   {Name: "Nintendo - GameCube", BrowseURL: "https://edgeemu.net/browse/nintendo-gamecube", Folder: "GC"},
	"n64":  {Name: "Nintendo - 64", BrowseURL: "https://edgeemu.net/browse/nintendo-64", Folder: "N64"},
	"nes":  {Name: "Nintendo - NES", BrowseURL: "https://edgeemu.net/browse/nintendo-nes", Folder: "NES"},
	"sat":  {Name: "Nintendo - Satellaview", BrowseURL: "https://edgeemu.net/browse/nintendo-satellaview", Folder: "SAT"},
	"vb":   {Name: "Nintendo - Virtual Boy", BrowseURL: "https://edgeemu.net/browse/nintendo-virtualboy", Folder: "VB"},
	"snes": {Name: "Nintendo - SNES", BrowseURL: "https://edgeemu.net/browse/nintendo-snes", Folder: "SNES"},
	// Panasonic
	"3do": {Name: "Panasonic - 3DO", BrowseURL: "https://edgeemu.net/browse/panasonic-3do", Folder: "3DO"},
	// Philips
	"cdi": {Name: "Philips - CDi", BrowseURL: "https://edgeemu.net/browse/philips-cdi", Folder: "CDI"},
	// RCA
	"studioii": {Name: "RCA - Studio II", BrowseURL: "https://edgeemu.net/browse/rca-studioii", Folder: "STUDIOII"},
	// Sega
	"32x":     {Name: "Sega - 32X", BrowseURL: "https://edgeemu.net/browse/sega-32x", Folder: "32X"},
	"dc":      {Name: "Sega - Dreamcast", BrowseURL: "https://edgeemu.net/browse/sega-dreamcast", Folder: "DC"},
	"gg":      {Name: "Sega - Game Gear", BrowseURL: "https://edgeemu.net/browse/sega-gamegear", Folder: "GG"},
	"sms":     {Name: "Sega - Master System / Mark III", BrowseURL: "https://edgeemu.net/browse/sega-sms", Folder: "SMS"},
	"scd":     {Name: "Sega - Mega-CD / Sega CD", BrowseURL: "https://edgeemu.net/browse/sega-cd", Folder: "SCD"},
	"genesis": {Name: "Sega - Mega Drive / Genesis", BrowseURL: "https://edgeemu.net/browse/sega-genesis", Folder: "MD"},
	"pico":    {Name: "Sega - PICO", BrowseURL: "https://edgeemu.net/browse/sega-pico", Folder: "PICO"},
	"saturn":  {Name: "Sega - Saturn", BrowseURL: "https://edgeemu.net/browse/sega-saturn", Folder: "SATURN"},
	"sg1000":  {Name: "Sega - SG-1000", BrowseURL: "https://edgeemu.net/browse/sega-sg1000", Folder: "SG1000"},
	// Sinclair
	"zx": {Name: "Sinclair - ZX Spectrum +3", BrowseURL: "https://edgeemu.net/browse/sinclair-zx-spectrum-3", Folder: "ZX"},
	// SNK
	"ngcd": {Name: "SNK - Neo Geo CD", BrowseURL: "https://edgeemu.net/browse/snk-neo-geo-cd", Folder: "NGCD"},
	"ngpc": {Name: "SNK - Neo Geo Pocket Color", BrowseURL: "https://edgeemu.net/browse/snk-ngpc", Folder: "NGPC"},
	// Watara
	"supervision": {Name: "Watara - Supervision", BrowseURL: "https://edgeemu.net/browse/watara-supervision", Folder: "SUPERVISION"},
}

// ── Setup helpers (methods on App) ────────────────────────────────────
