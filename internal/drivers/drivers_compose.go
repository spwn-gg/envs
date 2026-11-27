package drivers

// ComposeSpec is how a compose service runs: one Compose project per env, the user's files as written, and spwn's
// override file last (PRD 010). The container it produces is driven through ContainerSpec once it exists.
type ComposeSpec struct {
	// Project is the Compose project name (FR-3).
	Project string
	// ProjectDir is the directory relative paths in the Compose files resolve against: the env's worktree.
	ProjectDir string
	// Files are the user's Compose files, absolute, in order; Override is spwn's generated file, passed last.
	Files    []string
	Override string
	// Profiles are the Compose profiles to enable (--profile): the env's selection, so a profile-gated service the
	// selection includes can be started.
	Profiles []string
	// Service is the service's name in the Compose file.
	Service string
	// PassEnv are NAME=value pairs the compose CLI process gets in its environment, so an `environment: [NAME]`
	// entry in the override resolves to them. Secret values travel only this way (FR-5).
	PassEnv []string
}
