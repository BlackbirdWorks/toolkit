// Package lint scopes linting to changed Go packages and modules whose go.mod
// requirements or replaces changed.
package lint

// Cmd groups lint subcommands.
type Cmd struct {
	ModImpact ModImpactCmd `cmd:"" help:"Print package dirs directly importing modules changed in go.mod." name:"modimpact"`
	Changed   ChangedCmd   `cmd:"" help:"Resolve changed Go packages and run batched golangci-lint, go vet, and optional mulint-vet."`
}
