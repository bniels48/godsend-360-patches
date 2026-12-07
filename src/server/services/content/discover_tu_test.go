package content

import (
	"strings"
	"testing"

	"godsend/app"
	"godsend/models"
)

func TestDiscoverTUsFromIAMatchesNamesExactly(t *testing.T) {
	a := app.NewApp()
	names := []string{
		"Call of Duty - Modern Warfare 3 (USA) (v2).zip",
		"Call of Duty - Modern Warfare 3 (Europe) (v2).zip",
		"Halo 3 (World) (v1).zip",
		"Halo 3 - ODST (World) (v1).zip",
	}
	a.IAGameCache = map[string][]string{"tu": names}
	for _, n := range names {
		a.GameEntryMap[strings.ToLower(n)] = models.IAGameEntry{FileName: n, CollectionID: "microsoft_xbox360_title-updates"}
	}
	s := &Service{App: a}

	mw3 := s.discoverTUsFromIA("415608CB", "Call of Duty: Modern Warfare 3")
	if len(mw3) != 2 || mw3[0].ContentType != "000B0000" || mw3[0].TitleID != "415608CB" {
		t.Fatalf("MW3 = %+v", mw3)
	}
	halo := s.discoverTUsFromIA("4D5307E6", "Halo 3")
	if len(halo) != 1 || halo[0].DisplayName != "Halo 3 (World) (v1).zip" {
		t.Fatalf("Halo 3 picked up %+v", halo)
	}
	// XboxUnity's short name still finds the full No-Intro name.
	if mw2 := s.discoverTUsFromIA("41560817", "", "Modern Warfare 3"); len(mw2) != 2 {
		t.Fatalf("short name matched %d", len(mw2))
	}
	if got := s.discoverTUsFromIA("00000000", ""); got != nil {
		t.Fatalf("unknown name matched %+v", got)
	}
}
