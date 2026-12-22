package roadmap

import "testing"

func TestCacheKeyReflectsEveryInput(t *testing.T) {
	base := cacheKey("u", "t", 8, []string{"Arrays", "Graphs"}, []string{"sql"})
	if base != cacheKey("u", "t", 8, []string{"Graphs", "Arrays"}, []string{"sql"}) {
		t.Fatal("topic order must not matter")
	}
	for name, other := range map[string]string{
		"weeks": cacheKey("u", "t", 6, []string{"Arrays", "Graphs"}, []string{"sql"}),
		"weak":  cacheKey("u", "t", 8, []string{"Arrays"}, []string{"sql"}),
		"gaps":  cacheKey("u", "t", 8, []string{"Arrays", "Graphs"}, []string{"dp"}),
		"user":  cacheKey("v", "t", 8, []string{"Arrays", "Graphs"}, []string{"sql"}),
		"tier":  cacheKey("u", "x", 8, []string{"Arrays", "Graphs"}, []string{"sql"}),
	} {
		if other == base {
			t.Errorf("changing %s must change the cache key (stale-roadmap bug in the original)", name)
		}
	}
}
