package service

import (
	"fmt"
	"slices"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

var imageBaseModels = []string{"gpt-image-2", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "gpt-image-2.6", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst"}
var imagePaidPlans = []string{"plus", "team", "pro"}

type imageModelSpec struct{ base, route, plan string }

// IsImageModel reports whether model is a supported image model or the configured public alias.
func IsImageModel(model, configured string) bool {
	_, ok := parseImageModel(model, configured)
	return ok
}

func parseImageModel(model, configured string) (imageModelSpec, bool) {
	// The configured public alias keeps upstream's API-key route selection.
	if model != "" && model == configured {
		return imageModelSpec{}, true
	}
	model = strings.ToLower(strings.TrimSpace(model))
	spec := imageModelSpec{route: "web"}
	for _, plan := range imagePaidPlans {
		if strings.HasPrefix(model, plan+"-codex-") {
			spec.plan = plan
			model = strings.TrimPrefix(model, plan+"-")
			break
		}
	}
	if strings.HasPrefix(model, "codex-") {
		spec.route = "codex"
		model = strings.TrimPrefix(model, "codex-")
	}
	spec.base = model
	return spec, slices.Contains(imageBaseModels, model)
}

type imageSelection struct {
	routes, plans        []string
	webModel, codexModel string
}

func (s *AIService) selectImageModel(model string, identity Identity) (imageSelection, error) {
	spec, ok := parseImageModel(model, s.config.ImageModelName)
	selection := imageSelection{routes: identity.Routes, plans: identity.Plans, webModel: s.config.DefaultModel, codexModel: s.config.Image.CodexImageModel}
	if !ok {
		return selection, fmt.Errorf("unsupported image model: %s", model)
	}
	if spec.route != "" {
		if identity.Role != "admin" && !slices.Contains(identity.Routes, spec.route) {
			return selection, fmt.Errorf("API key does not allow the %s image route", spec.route)
		}
		selection.routes = []string{spec.route}
		if spec.route == "codex" {
			selection.codexModel = spec.base
			selection.plans = nil
			for _, plan := range imagePaidPlans {
				if (spec.plan == "" || spec.plan == plan) && (identity.Role == "admin" || len(identity.Plans) == 0 || slices.Contains(identity.Plans, plan)) {
					selection.plans = append(selection.plans, plan)
				}
			}
			if len(selection.plans) == 0 {
				return selection, fmt.Errorf("API key has no eligible paid plan for %s", model)
			}
		} else if spec.base != "gpt-image-2" {
			selection.webModel = spec.base
		}
	}
	if len(selection.routes) == 0 {
		return selection, fmt.Errorf("API key has no image route")
	}
	return selection, nil
}

func imageModelNames(accounts []repository.Account, configured string) []string {
	models := map[string]bool{}
	for _, account := range accounts {
		if account.Status != "正常" {
			continue
		}
		if configured != "" {
			models[configured] = true
		}
		for _, base := range imageBaseModels {
			models[base] = true
			if account.IsCodex && slices.Contains(imagePaidPlans, account.Type) {
				models["codex-"+base] = true
				models[account.Type+"-codex-"+base] = true
			}
		}
	}
	result := make([]string, 0, len(models))
	for model := range models {
		result = append(result, model)
	}
	slices.Sort(result)
	return result
}
