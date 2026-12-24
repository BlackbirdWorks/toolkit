// Package release implements release planning, tag creation, image tag calculation,
// version verification, outcome guarding, and GHCR staging cleanup.
package release

// Cmd groups release subcommands.
type Cmd struct {
	Plan              PlanCmd              `cmd:"" help:"Compute the next release version and validate release rules."`
	Images            ImagesCmd            `cmd:"" help:"Extract deduplicated image names and sha256 digests from GoReleaser artifacts.json."`
	ImageTags         ImageTagsCmd         `cmd:"" help:"Compute non-backwards Docker image tags for a release version." name:"image-tags"`
	CreateTag         CreateTagCmd         `cmd:"" help:"Create and verify an annotated git tag via the GitHub REST API." name:"create-tag"`
	Outcome           OutcomeCmd           `cmd:"" help:"Verify a release workflow did not end green without publishing."`
	CheckVersion      CheckVersionCmd      `cmd:"" help:"Verify a binary's --version output matches the expected release version." name:"check-version"`
	SnapshotImage     SnapshotImageCmd     `cmd:"" help:"Select the single staging snapshot image matching an architecture." name:"snapshot-image"`
	StagingVersions   StagingVersionsCmd   `cmd:"" help:"Filter GHCR package versions that carry only staging tags." name:"staging-versions"`
	SignatureVersions SignatureVersionsCmd `cmd:"" help:"Filter GHCR package versions carrying only cosign/referrer tags of a digest." name:"signature-versions"`
	CleanupStaging    CleanupStagingCmd    `cmd:"" help:"Delete the staging image and its signature versions from GHCR." name:"cleanup-staging"`
	Prune             PruneCmd             `cmd:"" help:"Delete old GitHub Releases while keeping the newest N."`
}
