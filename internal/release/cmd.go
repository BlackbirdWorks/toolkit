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
	NotesFooter       NotesFooterCmd       `cmd:"" help:"Write a release notes footer from report files." name:"notes-footer"`
	PrebuiltEnv       PrebuiltEnvCmd       `cmd:"" help:"Prepare a GoReleaser run that imports prebuilt binaries." name:"prebuilt-env"`
	ExportBinaries    ExportBinariesCmd    `cmd:"" help:"Copy GoReleaser-built binaries into <out>/<triple>/<name>." name:"export-binaries"`
	ImportBinary      ImportBinaryCmd      `cmd:"" help:"Place a prebuilt binary into target/<triple>/release/<name> for GoReleaser." name:"import-binary"`
	VerifyFiles       VerifyFilesCmd       `cmd:"" help:"Download draft release assets by ID and verify checksums, signature, and attestations." name:"verify-files"`
	VerifyImages      VerifyImagesCmd      `cmd:"" help:"Verify cosign signatures, attestations, and platform manifests of published images." name:"verify-images"`
	Preflight         PreflightCmd         `cmd:"" help:"Validate release preconditions (unpublished, required check, HEAD, absent tag)."`
	DraftID           DraftIDCmd           `cmd:"" help:"Find the single draft GitHub Release ID for a tag." name:"draft-id"`
	Publish           PublishCmd           `cmd:"" help:"Tag the verified image digest and publish the draft GitHub Release."`
}
