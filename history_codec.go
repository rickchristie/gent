package gent

import (
	"fmt"

	core "github.com/rickchristie/gent/internal/core"
)

// EncodedValue preserves concrete types across process boundaries. Ordinary JSON decoding of
// interface fields loses content-part implementations, numeric types, and typed tool metadata.
type EncodedValue = core.EncodedValue

// ValueCodec supplies a versioned representation for an application-owned value. Decode must
// return an owned value and enforce its own allocation limits. Gent supplies a separate input
// buffer for each Decode call; do not return shared mutable results across calls.
type ValueCodec = core.ValueCodec

// CodecRegistry binds wire names to concrete types. Register custom types before starting a run;
// decoding never loads code or guesses a Go type from an untrusted checkpoint.
// Gent upgrades read durable storage v4 and later without application data migrations.
// Application codecs remain responsible for reading their own saved representations.
type CodecRegistry = core.CodecRegistry

func NewCodecRegistry(options ...CodecOption) *CodecRegistry {
	return core.NewCodecRegistry(options...)
}

// CodecProvider supplies bindings needed to read and write saved runs. A loop, a tool chain,
// a tool catalog and a ToolSpec can contribute to the same registry without starting a run.
type CodecProvider interface {
	RegisterCodecs(*CodecRegistry) error
}

// NewConfiguredCodecRegistry registers providers in order. Include specifications for retired
// tools whose calls remain in storage. The first failure returns no partial registry.
// For custom limits or compression, call RegisterCodecs on a registry made with NewCodecRegistry.
func NewConfiguredCodecRegistry(providers ...CodecProvider) (*CodecRegistry, error) {
	codecs := NewCodecRegistry()
	for i, provider := range providers {
		if err := provider.RegisterCodecs(codecs); err != nil {
			return nil, fmt.Errorf("gent: register codec provider %d (%T): %w", i, provider, err)
		}
	}
	return codecs, nil
}
