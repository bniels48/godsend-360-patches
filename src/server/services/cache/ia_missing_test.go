package cache

import (
	"reflect"
	"testing"

	"godsend/models"
)

func TestMissingCollections(t *testing.T) {
	legacy := models.PlatformCache{GameEntries: map[string]models.IAGameEntry{"a": {CollectionID: "one"}, "b": {CollectionID: "two"}}}
	if got := missingCollections(legacy, []string{"one", "two", "three"}); !reflect.DeepEqual(got, []string{"three"}) {
		t.Fatalf("legacy: %v", got)
	}
	saved := models.PlatformCache{Collections: []string{"one", "two"}, GameEntries: map[string]models.IAGameEntry{}}
	if got := missingCollections(saved, []string{"one", "two", "three"}); !reflect.DeepEqual(got, []string{"three"}) {
		t.Fatalf("saved: %v", got)
	}
	if got := missingCollections(saved, []string{"one", "two"}); len(got) != 0 {
		t.Fatalf("complete: %v", got)
	}
}
