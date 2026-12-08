package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/rickchristie/gent/internal/livepins"
)

// Each release has its own dated review. A new release or a change to the configured
// models requires a new comparison before the gate spends provider credits.
type modelReview struct {
	Release   string                 `json:"release"`
	CheckedOn string                 `json:"checkedOn"`
	Providers map[string]modelChoice `json:"providers"`
}

type modelChoice struct {
	ConfiguredModel      string               `json:"configuredModel"`
	ConfiguredImageModel string               `json:"configuredImageModel"`
	Model                string               `json:"model"`
	ImageModel           string               `json:"imageModel"`
	Pins                 map[string]string    `json:"pins"`
	Cases                map[string]caseModel `json:"cases"`
	Comparison           []string             `json:"comparison"`
	Coverage             []string             `json:"coverage"`
	Sources              []string             `json:"sources"`
}

type caseModel struct {
	Model  string `json:"model"`
	Reason string `json:"reason"`
}

func readModelReview(path, version string) (*modelReview, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read release model review: %w", err)
	}
	var review modelReview
	if err := json.Unmarshal(data, &review); err != nil {
		return nil, fmt.Errorf("read release model review: %w", err)
	}
	if version == "" || review.Release != version {
		return nil, fmt.Errorf("model review is for %q, release is %q", review.Release, version)
	}
	date, err := time.Parse(time.DateOnly, review.CheckedOn)
	if err != nil || date.After(time.Now().UTC()) {
		return nil, fmt.Errorf("model review needs a UTC date on or before today")
	}
	return &review, nil
}

func validModelID(id string) bool {
	return id != "" && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "\x00\r\n")
}

func hasReviewText(lines []string) bool {
	return slices.ContainsFunc(lines, func(s string) bool { return strings.TrimSpace(s) != "" })
}

func (choice modelChoice) validate(provider string) error {
	if !validModelID(choice.Model) || (choice.ImageModel != "" && !validModelID(choice.ImageModel)) {
		return fmt.Errorf("%s model review needs valid model IDs", provider)
	}
	if !hasReviewText(choice.Comparison) || !hasReviewText(choice.Coverage) ||
		len(choice.Sources) == 0 {
		return fmt.Errorf("%s review needs a price comparison, coverage and sources", provider)
	}
	for _, source := range choice.Sources {
		u, err := url.Parse(source)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return fmt.Errorf("%s model review needs HTTPS source links", provider)
		}
	}
	for name, selected := range choice.Cases {
		if name == "" || !validModelID(selected.Model) || strings.TrimSpace(selected.Reason) == "" {
			return fmt.Errorf("%s review needs a test name, model ID and reason per case", provider)
		}
	}
	for id, reason := range choice.Pins {
		if !validModelID(id) || strings.TrimSpace(reason) == "" {
			return fmt.Errorf("%s model review needs a model ID and reason for each pin", provider)
		}
	}
	for _, id := range livepins.Required(provider) {
		if _, ok := choice.Pins[id]; !ok {
			return fmt.Errorf("%s model review is missing the regression pin %q", provider, id)
		}
	}
	return nil
}

func (r *modelReview) providerEnv(provider, test string, env []string) ([]string, error) {
	choice, ok := r.Providers[provider]
	if !ok {
		return nil, fmt.Errorf("model review has no entry for %s", provider)
	}
	if err := choice.validate(provider); err != nil {
		return nil, err
	}
	prefix := providerPrefix(provider)
	var model, image string
	var required bool
	result := make([]string, 0, len(env)+3)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case prefix + "MODEL":
			model = value
		case prefix + "IMAGE_MODEL":
			image = value
		default:
			result = append(result, entry)
			if key == "GENT_LIVE_REQUIRE_ALL" {
				required = value == "1"
			}
		}
	}
	if model != choice.ConfiguredModel || image != choice.ConfiguredImageModel {
		return nil, fmt.Errorf("%s configured model settings changed since the review", provider)
	}
	needsImage := image != "" || provider == "OpenAI" || provider == "xAI" ||
		(provider == "OpenRouter" && required)
	if needsImage && choice.ImageModel == "" {
		return nil, fmt.Errorf("%s model review must select an image model", provider)
	}
	selected := choice.Model
	if special, ok := choice.Cases[test]; ok {
		selected = special.Model
	}
	ids := []string{selected}
	if choice.ImageModel != "" {
		ids = append(ids, choice.ImageModel)
	}
	for id := range choice.Pins {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return append(result, prefix+"MODEL="+selected, prefix+"IMAGE_MODEL="+choice.ImageModel,
		"GENT_LIVE_REVIEWED_MODELS="+strings.Join(slices.Compact(ids), "\n")), nil
}
