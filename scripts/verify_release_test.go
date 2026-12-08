// The real launcher and envrun select providers and models. Command fixtures record the selected
// environment and commands without contacting a provider or running a second release gate.
package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReleaseGateNativeLive(t *testing.T) {
	type input struct {
		failNative bool
		lastModel  string
		missingPin bool
	}
	type expected struct {
		exit   int
		openAI []string
		xAI    []string
	}
	type scenario struct {
		name string
		input
		expected
	}
	modelCalls := func(provider string) []string {
		return []string{
			"test ./models -run ^TestLiveProviders$/^" + provider + "$ -count=1 -timeout 300s",
			"test ./models -run ^TestLiveImages$/^" + provider + "$ -count=1 -timeout 300s",
			"test ./models -run ^TestNativeLive$/^" + provider + "$ -count=1 -timeout 300s",
		}
	}
	scenarios := func(provider string) []string {
		var calls []string
		for _, task := range []string{"airline", "ecommerce"} {
			calls = append(calls, "-C examples/chat test -run ^TestLiveChatScenarios$/^"+
				provider+"$/^"+task+"$ -count=1 -timeout 300s")
		}
		return calls
	}
	openAI := append(modelCalls("OpenAI"), scenarios("openai")...)
	xAI := append(modelCalls("xAI"), scenarios("xai")...)
	xAI = append(xAI, "test ./models -run ^TestStreaming -count=1 -timeout 300s",
		"test -p 1 ./integrationtest/airline ./integrationtest/ecommerce -count=1 -timeout 300s")
	cases := []scenario{
		{"success", input{false, "old-xai", false}, expected{0,
			append(slices.Clone(openAI), "examples/chat/tests/browser.mjs"), xAI}},
		{"native failure", input{true, "old-xai", false}, expected{1, modelCalls("OpenAI"), xAI}},
		{"last provider changed", input{false, "unreviewed", false}, expected{1, nil, nil}},
		{"last provider missing pin", input{false, "old-xai", true}, expected{1, nil, nil}},
	}

	bin := filepath.Join(t.TempDir(), "envrun")
	if out, err := exec.Command("go", "build", "-o", bin, "./envrun").CombinedOutput(); err != nil {
		t.Fatalf("build envrun: %v: %s", err, out)
	}
	gate, err := os.ReadFile("verify-release.sh")
	if !assert.NoError(t, err) {
		return
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			assert.NoError(t, os.Mkdir(filepath.Join(root, "scripts"), 0o755))
			assert.NoError(t, os.Mkdir(filepath.Join(root, "bin"), 0o755))
			review := gateModelReview
			if tc.missingPin {
				review = strings.ReplaceAll(review, "grok-4.20-0309-reasoning", "obsolete-pin")
			}
			for file, script := range map[string]string{
				"scripts/verify-release.sh": string(gate), "bin/go": gateGoFixture,
				"bin/node": gateNodeFixture, "bin/npm": "#!/bin/sh\nexit 0\n",
				"review.json": review, ".env": `GENT_TEST_OPENAI_KEY=fixture
GENT_TEST_XAI_KEY=fixture
GENT_TEST_XAI_MODEL=` + tc.input.lastModel,
			} {
				assert.NoError(t, os.WriteFile(filepath.Join(root, file), []byte(script), 0o700))
			}
			cmd := exec.Command("bash", filepath.Join(root, "scripts/verify-release.sh"), "v1.2.3")
			cmd.Env = slices.DeleteFunc(os.Environ(), func(s string) bool {
				return strings.HasPrefix(s, "GENT_") || strings.HasPrefix(s, "GATE_")
			})
			cmd.Env = append(cmd.Env, "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"),
				"GATE_ENV_RUN="+bin, "GATE_DIR="+root, "RELEASE_REPORT_DIR="+root+"/report",
				"GENT_RELEASE_MODEL_REVIEW="+filepath.Join(root, "review.json"))
			if tc.input.failNative {
				cmd.Env = append(cmd.Env, "GATE_FAIL_NATIVE=1")
			}
			out, err := cmd.CombinedOutput()
			if tc.exit == 0 {
				assert.NoError(t, err, "%s", out)
			} else if failure, ok := err.(*exec.ExitError); assert.True(t, ok, "%s", out) {
				assert.Equal(t, tc.exit, failure.ExitCode(), "%s", out)
			}
			for provider, want := range map[string][]string{"OpenAI": tc.openAI, "xAI": tc.xAI} {
				data, err := os.ReadFile(filepath.Join(root, provider+".calls"))
				if want == nil {
					assert.ErrorIs(t, err, os.ErrNotExist)
					continue
				}
				if assert.NoError(t, err) {
					assert.Equal(t, want, strings.Split(strings.TrimSpace(string(data)), "\n"))
				}
			}
		})
	}
}

const gateModelReview = `{
  "release": "v1.2.3", "checkedOn": "2025-01-01",
  "providers": {
    "OpenAI": {"model":"text-o","imageModel":"image-o","comparison":["prices"],
      "cases":{"TestNativeLive":{"model":"program-o","reason":"complete program"}},
      "coverage":["tools"],"sources":["https://example.org/catalog"]},
    "xAI": {"configuredModel":"old-xai","model":"text-x","imageModel":"image-x",
      "pins":{"grok-4.3":"stream","grok-4.7":"scenarios","grok-4.20-0309-reasoning":"reasoning"},
      "comparison":["prices"],"coverage":["images"],
      "sources":["https://example.org/catalog"]}
  }
}`

const gateRecordCall = `
if [[ ${GENT_TEST_OPENAI_KEY:-} == fixture ]]; then
  expectedModel=text-o
  if [[ "$*" == *'^TestNativeLive$/'* ]]; then expectedModel=program-o; fi
  [[ "$GENT_TEST_OPENAI_MODEL" == "$expectedModel" && "$GENT_TEST_OPENAI_IMAGE_MODEL" == image-o ]]
  [[ "$GENT_LIVE_REVIEWED_MODELS" == "image-o"$'\n'"$expectedModel" ]]
  printf '%s\n' "$*" >>"$GATE_DIR/OpenAI.calls"
elif [[ ${GENT_TEST_XAI_KEY:-} == fixture ]]; then
  [[ "$GENT_TEST_XAI_MODEL" == text-x && "$GENT_TEST_XAI_IMAGE_MODEL" == image-x ]]
  [[ "$GENT_LIVE_REVIEWED_MODELS" == 'grok-4.20-0309-reasoning
grok-4.3
grok-4.7
image-x
text-x' ]]
  printf '%s\n' "$*" >>"$GATE_DIR/xAI.calls"
fi
`

const gateNodeFixture = `#!/usr/bin/env bash
set -eu
` + gateRecordCall

const gateGoFixture = `#!/usr/bin/env bash
set -eu
if [[ "$*" == '-C scripts build -o '* ]]; then
  if [[ "${@: -1}" == ./envrun ]]; then
    cp "$GATE_ENV_RUN" "$5"
  else
    printf '#!/bin/sh\nexit 0\n' >"$5"
    chmod +x "$5"
  fi
elif [[ "$1" == install ]]; then
  mkdir -p "$GOBIN"
  printf '#!/bin/sh\nexit 0\n' >"$GOBIN/gent"
  chmod +x "$GOBIN/gent"
elif [[ "$*" == *' -list '* ]]; then
  for name in TestLiveProviders TestLiveImages TestNativeLive TestNativeFixture; do
    if [[ "$name" =~ ${@: -1} ]]; then printf '%s\n' "$name"; fi
  done
else
` + gateRecordCall + `
  if [[ "${GATE_FAIL_NATIVE:-}" == 1 && "$*" == *'^TestNativeLive$/^OpenAI$'* ]]; then exit 7; fi
fi
`
