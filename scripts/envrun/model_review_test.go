package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSelectReviewedModels(t *testing.T) {
	type input struct {
		version string
		body    string
		env     []string
	}
	type expected struct {
		env []string
		err string
	}
	type testCase struct {
		name string
		input
		expected
	}
	const valid = `{"release":"v1.0.0","checkedOn":"2025-01-01","providers":{"OpenAI":{
		"configuredModel":"old","model":"cheap","imageModel":"image","pins":{"old":"native stream"},
		"comparison":["standard token rates"],"coverage":["tools and images"],
		"sources":["https://example.org/prices"]}}}`
	const missingImage = `{"release":"v1.0.0","checkedOn":"2025-01-01","providers":{"OpenAI":{
		"model":"cheap","comparison":["prices"],"coverage":["tools"],
		"sources":["https://example.org/prices"]}}}`
	const blank = `{"release":"v1.0.0","checkedOn":"2025-01-01","providers":{"OpenAI":{
		"model":"cheap","comparison":[" "],"coverage":["tools"],"sources":["https://example.org"]}}}`
	const pin = `{"release":"v1.0.0","checkedOn":"2025-01-01","providers":{"OpenAI":{
		"model":"cheap","pins":{"old":""},"comparison":["prices"],"coverage":["tools"],
		"sources":["https://example.org"]}}}`
	cases := []testCase{
		{"apply reviewed IDs", input{"v1.0.0", valid, []string{
			"GENT_TEST_OPENAI_MODEL=old", "GENT_TEST_OPENAI_KEY=fixture",
		}}, expected{env: []string{
			"GENT_TEST_OPENAI_KEY=fixture", "GENT_TEST_OPENAI_MODEL=cheap",
			"GENT_TEST_OPENAI_IMAGE_MODEL=image", `GENT_LIVE_REVIEWED_MODELS=cheap
image
old`,
		}}},
		{"different release", input{"v1.1.0", valid, nil},
			expected{err: `model review is for "v1.0.0", release is "v1.1.0"`}},
		{"explicit configuration changed", input{"v1.0.0", valid, nil},
			expected{err: "OpenAI configured model settings changed since the review"}},
		{"image coverage lost", input{"v1.0.0", missingImage, nil},
			expected{err: "OpenAI model review must select an image model"}},
		{"missing cost review", input{"v1.0.0", blank, nil},
			expected{err: "OpenAI review needs a price comparison, coverage and sources"}},
		{"missing pin reason", input{"v1.0.0", pin, nil},
			expected{err: "OpenAI model review needs a model ID and reason for each pin"}},
		{"missing provider", input{"v1.0.0", `{"release":"v1.0.0","checkedOn":"2025-01-01"}`, nil},
			expected{err: "model review has no entry for OpenAI"}},
		{"future review", input{"v1.0.0", `{"release":"v1.0.0","checkedOn":"9999-01-01"}`, nil},
			expected{err: "model review needs a UTC date on or before today"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "review.json")
			if !assert.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600)) {
				return
			}
			actual := expected{}
			review, err := readModelReview(path, tc.version)
			if err == nil {
				actual.env, err = review.providerEnv("OpenAI", "", tc.input.env)
			}
			if err != nil {
				actual.err = err.Error()
			}
			assert.Equal(t, tc.expected, actual)
		})
	}
}
