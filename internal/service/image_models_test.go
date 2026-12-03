package service

import (
	"slices"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestImageAliasRoutesAndBackendModels(t *testing.T) {
	service := &AIService{config: &config.Config{ImageModelName: "gpt-image-2.6", DefaultModel: "auto", Image: config.ImageSettings{CodexImageModel: "configured-image"}}}
	admin := Identity{Role: "admin", Routes: []string{"web"}}
	for _, base := range imageBaseModels {
		t.Run(base, func(t *testing.T) {
			selected, err := service.selectImageModel(base, admin)
			if err != nil {
				t.Fatal(err)
			}
			expected := base
			if base == "gpt-image-2" || base == service.config.ImageModelName {
				expected = "auto"
			}
			if selected.webModel != expected || !slices.Equal(selected.routes, []string{"web"}) {
				t.Fatalf("wrong Web selection: %#v", selected)
			}
			for _, prefix := range []string{"", "plus-", "team-", "pro-"} {
				model := prefix + "codex-" + base
				selected, err := service.selectImageModel(model, admin)
				if err != nil {
					t.Fatal(err)
				}
				if selected.codexModel != base || !slices.Equal(selected.routes, []string{"codex"}) {
					t.Fatalf("wrong Codex selection: %#v", selected)
				}
				if prefix == "" && !slices.Equal(selected.plans, []string{"plus", "team", "pro"}) {
					t.Fatal("Codex alias must exclude free accounts")
				}
				if prefix != "" && !slices.Equal(selected.plans, []string{prefix[:len(prefix)-1]}) {
					t.Fatal("plan prefix ignored")
				}
			}
		})
	}
	identity := Identity{Role: "user", Routes: []string{"codex"}, Plans: []string{"team"}}
	selected, err := service.selectImageModel("gpt-image-2.6", identity)
	if err != nil || selected.codexModel != "configured-image" || !slices.Equal(selected.plans, identity.Plans) || !slices.Equal(selected.routes, identity.Routes) {
		t.Fatal("configured public alias changed upstream routing")
	}
	for _, model := range []string{"gpt-image-unknown", "plus-gpt-image-2.6-flare", "free-codex-gpt-image-2"} {
		if service.IsImageModel(model) {
			t.Errorf("accepted invalid alias %s", model)
		}
	}
}

func TestImageAliasesCannotBypassKeyPermissions(t *testing.T) {
	service := &AIService{config: &config.Config{ImageModelName: "gpt-image-2.6"}}
	for _, test := range []struct {
		model         string
		routes, plans []string
	}{
		{"codex-gpt-image-2.6-flare", []string{"web"}, nil},
		{"gpt-image-2.6-sunburst", []string{"codex"}, nil},
		{"pro-codex-gpt-image-2", []string{"codex"}, []string{"plus"}},
		{"codex-gpt-image-2", []string{"codex"}, []string{"free"}},
		{"gpt-image-2.6", nil, nil},
	} {
		if _, err := service.selectImageModel(test.model, Identity{Role: "user", Routes: test.routes, Plans: test.plans}); err == nil {
			t.Errorf("permission bypass for %s", test.model)
		}
	}
	selected, err := service.selectImageModel("codex-gpt-image-2.6-sunburst", Identity{Role: "user", Routes: []string{"web", "codex"}, Plans: []string{"free", "team"}})
	if err != nil || !slices.Equal(selected.plans, []string{"team"}) {
		t.Fatal("plan intersection failed")
	}
}

func TestImageCatalogReflectsCodexCapability(t *testing.T) {
	if len(imageModelNames(nil, "custom-image")) != 0 {
		t.Fatal("advertised images without accounts")
	}
	for _, test := range []struct {
		name    string
		account repository.Account
		codex   bool
	}{
		{"free codex", repository.Account{IsCodex: true, Type: "free", Status: "正常"}, false},
		{"plus web", repository.Account{Type: "plus", Status: "正常"}, false},
		{"plus codex", repository.Account{IsCodex: true, Type: "plus", Status: "正常"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			models := imageModelNames([]repository.Account{test.account}, "custom-image")
			if !slices.Contains(models, "custom-image") || !slices.Contains(models, "gpt-image-2.6-sunburst") {
				t.Fatal("missing Web image models")
			}
			if slices.Contains(models, "codex-gpt-image-2.6-sunburst") != test.codex || slices.Contains(models, "plus-codex-gpt-image-2.6-sunburst") != test.codex {
				t.Fatal("wrong Codex capability")
			}
			if slices.Contains(models, "team-codex-gpt-image-2.6-sunburst") {
				t.Fatal("advertised missing plan")
			}
		})
	}
	if models := imageModelNames([]repository.Account{{Status: "禁用", Type: "pro", IsCodex: true}}, "custom-image"); len(models) != 0 {
		t.Fatal("disabled account advertised models")
	}
}
