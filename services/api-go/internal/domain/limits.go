package domain

// MaxArtifactBytes is the contract's artifact size cap (5 MiB).
const MaxArtifactBytes = 5 * 1024 * 1024

// RequiredSchemaVersion is the minimum Goose migration version this build needs.
const RequiredSchemaVersion = 3

// ActorLabel is the fixed local demo label stamped on every review (the app has no authentication).
const ActorLabel = "local-demo-user"
