package examples

import (
	"context"
	"errors"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
)

// docs:start lookup-config
const lookupOrder = "lookup_order"

type LookupConfig struct {
	OrderID    string `json:"orderId"`
	Deprecated bool   `json:"deprecated,omitempty"`
}

func (*LookupConfig) ToolId() string       { return lookupOrder }
func (c *LookupConfig) IsDeprecated() bool { return c.Deprecated }

func (c *LookupConfig) validate() error {
	if c.OrderID == "" {
		return errors.New("select an order before enabling lookup")
	}
	return nil
}

// docs:end lookup-config

// docs:start lookup-bind
func (service *orderService) forRun(c *LookupConfig) gent.ToolHandler[*lookupInput] {
	return func(ctx context.Context, input *lookupInput) (*gent.ToolExecutionResponse, error) {
		if input.ID != c.OrderID {
			return &gent.ToolExecutionResponse{Status: gent.ToolBlocked,
				Instructions: "This order is outside the current request."}, nil
		}
		return service.Lookup(ctx, input)
	}
}

// docs:end lookup-bind

func orderCatalog(service *orderService) (*toolchain.Catalog, error) {
	// docs:start lookup-catalog
	catalog := toolchain.NewCatalog()
	spec := gent.DefineToolSpec[*lookupInput](lookupOrder).
		InputCodec("orders.lookup.input", 1).
		InputCodecAlias("example.com/shop/oldtools/lookupInput", 1).
		Description("Read the order with the supplied ID.").MustBuild()

	err := toolchain.RegisterTool(catalog, spec, (*LookupConfig).validate, service.forRun)
	if err != nil {
		return nil, err
	}
	// docs:end lookup-catalog
	return catalog, nil
}

func selectOrder(catalog *toolchain.Catalog) ([]*toolchain.SavedTool, error) {
	// docs:start lookup-select
	saved, err := catalog.Encode([]toolchain.ToolConfig{
		&LookupConfig{OrderID: "ABC"},
	})
	if err != nil {
		return nil, err
	}
	// docs:end lookup-select
	return saved, nil
}

func catalogWorker(model gent.Model, catalog *toolchain.Catalog, saved []*toolchain.SavedTool) (
	*executor.Runner[string], error,
) {
	// docs:start lookup-codecs
	loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
	codecs, err := gent.NewConfiguredCodecRegistry(loop, catalog)
	if err != nil {
		return nil, err
	}
	// docs:end lookup-codecs
	// docs:start lookup-chain
	chain, err := catalog.Build(saved)
	if err != nil {
		return nil, err
	}
	runner := executor.NewRunner(loop, &gent.Config{
		Runtime: gent.NewRuntime(gent.ModelRegistry{gent.DefaultModelId: model}),
		Codecs:  codecs, ToolChain: chain})
	// docs:end lookup-chain
	return runner, nil
}
