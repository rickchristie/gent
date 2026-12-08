// Command envrun loads provider test settings as data, without executing .env shell expressions.
// Fixture suites receive no live-provider settings. Live suites receive one selected provider.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/joho/godotenv"
)

// CRITICAL: never schedule live Gemini or Vertex AI. Reusing a personal key could cause an
// account suspension. Do not treat these names as unconfigured providers that a key can enable.
var fixtureProviders = []string{"Gemini", "VertexAI"}
var providers = []string{"OpenAI", "Anthropic", "xAI", "DeepSeek",
	"OpenRouter", "vLLM", "Ollama", "llama.cpp", "SGLang"}

func providerPrefix(provider string) string {
	return "GENT_TEST_" + strings.ReplaceAll(strings.ToUpper(provider), ".", "") + "_"
}

func configured(values map[string]string, provider string) bool {
	prefix := providerPrefix(provider)
	switch provider {
	case "OpenRouter":
		return values[prefix+"KEY"] != "" && values[prefix+"MODEL"] != ""
	case "vLLM", "Ollama", "llama.cpp", "SGLang":
		return values[prefix+"URL"] != "" && values[prefix+"MODEL"] != ""
	default:
		return values[prefix+"KEY"] != ""
	}
}

func providerSetting(key string) bool {
	// Drop Google keys, ADC settings and quota projects from child environments. Only test-owned
	// fixtures may supply Google credentials, including during require-all release checks.
	return strings.HasPrefix(key, "GENT_TEST_") || strings.HasPrefix(key, "GENT_LIVE_") ||
		strings.HasPrefix(key, "GOOGLE_") || strings.HasPrefix(key, "GEMINI_") ||
		strings.HasPrefix(key, "CLOUDSDK_AUTH_")
}

func environment(file, provider string, inherited []string) ([]string, []string, error) {
	values, err := godotenv.Read(file)
	if os.IsNotExist(err) {
		values = map[string]string{}
	} else if err != nil {
		// A dotenv parse error can contain a credential line. Do not print its raw text.
		return nil, nil, fmt.Errorf("cannot parse provider settings in %s", file)
	}
	result := make([]string, 0, len(inherited))
	for _, entry := range inherited {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
		if !providerSetting(key) {
			result = append(result, entry)
		}
	}
	var available []string
	for _, name := range providers {
		if configured(values, name) {
			available = append(available, name)
		}
	}
	if provider == "" {
		return result, available, nil
	}
	if slices.Contains(fixtureProviders, provider) {
		return nil, available, fmt.Errorf("%s tests use local fixtures only", provider)
	}
	if !slices.Contains(available, provider) {
		return nil, available, fmt.Errorf("live provider %s has no complete configuration", provider)
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if !strings.HasPrefix(key, providerPrefix(provider)) && key != "GENT_LIVE_REQUIRE_ALL" &&
			key != "GENT_LIVE_REPORT_DIR" && key != "GENT_LIVE_VERSION" {
			continue
		}
		result = append(result, key+"="+values[key])
	}
	return result, available, nil
}

func main() {
	file := flag.String("env-file", ".env", "Provider settings file; existing environment wins")
	provider := flag.String("provider", "", "One live provider; empty selects fixture-only settings")
	list := flag.Bool("list", false, "List configured live providers without revealing credentials")
	reviewFile := flag.String("model-review", "", "Release model selections and price comparison")
	version := flag.String("release", "", "Version covered by the model review")
	test := flag.String("case", "", "Release check that selects the reviewed model")
	flag.Parse()
	env, available, err := environment(*file, *provider, os.Environ())
	if err != nil {
		log.Fatal(err)
	}
	if *reviewFile != "" {
		review, err := readModelReview(*reviewFile, *version)
		if err != nil {
			log.Fatal(err)
		}
		if *list {
			// Check the complete set before publishing the list or starting a paid process.
			for _, name := range available {
				settings, _, err := environment(*file, name, os.Environ())
				if err != nil {
					log.Fatal(err)
				}
				if _, err := review.providerEnv(name, "", settings); err != nil {
					log.Fatal(err)
				}
			}
		} else {
			env, err = review.providerEnv(*provider, *test, env)
			if err != nil {
				log.Fatal(err)
			}
		}
	}
	if *list {
		fmt.Fprintf(os.Stderr, "%s: local fixtures only\n", strings.Join(fixtureProviders, ", "))
		for _, name := range providers {
			if slices.Contains(available, name) {
				fmt.Println(name)
			} else {
				fmt.Fprintf(os.Stderr, "%s: no complete live configuration\n", name)
			}
		}
		return
	}
	if flag.NArg() == 0 {
		log.Fatal("supply a command after --")
	}
	command := exec.Command(flag.Arg(0), flag.Args()[1:]...)
	command.Env = env
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			os.Exit(exit.ExitCode())
		}
		log.Fatal(err)
	}
}
