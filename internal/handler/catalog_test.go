package handler

import "testing"

func TestCatalogModelDataImageTypes(t *testing.T) {
	images := []string{"custom-image"}
	for _, base := range []string{"gpt-image-2", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "gpt-image-2.6", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst"} {
		for _, prefix := range []string{"", "codex-", "plus-codex-", "team-codex-", "pro-codex-"} {
			images = append(images, prefix+base)
		}
	}
	others := []string{"auto", "gpt-6-luna", "gpt-image-unknown", "free-codex-gpt-image-2.6", "plus-gpt-image-2.6"}
	ids := append(append([]string{}, images...), others...)
	for _, configured := range []string{"gpt-image-2.6", "custom-image"} {
		t.Run(configured, func(t *testing.T) {
			data := catalogModelData(ids, configured)
			if len(data) != len(ids) {
				t.Fatalf("got %d models, want %d", len(data), len(ids))
			}
			for i, item := range data {
				wantImage := i < len(images) && (ids[i] != "custom-image" || configured == "custom-image")
				if (item["type"] == "image") != wantImage {
					t.Errorf("model %s: type = %v, want image = %t", ids[i], item["type"], wantImage)
				}
				if item["id"] != ids[i] || item["root"] != ids[i] || item["object"] != "model" || item["permission"] == nil {
					t.Errorf("invalid model metadata: %#v", item)
				}
			}
		})
	}
}
