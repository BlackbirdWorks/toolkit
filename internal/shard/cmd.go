// Package shard partitions Go packages, test functions, and build-tag test groups
// deterministically across CI matrix shards.
package shard

// Cmd groups sharding subcommands.
type Cmd struct {
	Packages PackagesCmd `cmd:"" help:"Partition Go packages deterministically using round-robin or LPT LOC balancing."`
	Tests    TestsCmd    `cmd:"" help:"Discover Test* functions via Go AST and emit a round-robin -run regex for a shard."`
	Groups   GroupsCmd   `cmd:"" help:"Partition packages into named unit groups plus tag-only integration/e2e groups."`
}
