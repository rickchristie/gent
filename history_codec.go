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
// Gent upgrades read durable storage v6 and later without application data migrations.
// Application codecs remain responsible for reading their own saved representations.
type CodecRegistry = core.CodecRegistry

func NewCodecRegistry(options ...CodecOption) *CodecRegistry {
	return core.NewCodecRegistry(options...)
}

// CodecProvider supplies bindings needed to read and write saved runs. An archive reader can
// combine react.Codecs() with a tool catalog or ToolSpec. A worker can supply its configured
// loop and tool chain to include the declared output and tool inputs.
type CodecProvider interface {
	RegisterCodecs(*CodecRegistry) error
}

// LoopDataCodec binds a checkpoint type and version to a trusted factory. The factory
// must return an independent instance on each call, including concurrent calls. Gent
// calls it once at registration to read the identity. Decoding a task never calls it.
// Register each type on the queue writer and on workers that admit or resume these runs.
func LoopDataCodec(factory func() LoopData) CodecProvider {
	return loopDataProvider{factory}
}

type loopDataProvider struct{ factory func() LoopData }

func (p loopDataProvider) RegisterCodecs(c *CodecRegistry) error {
	return core.RegisterLoopData(c, p.factory)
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
