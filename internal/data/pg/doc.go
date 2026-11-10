// Package pg holds what spwn knows about a Postgres data directory found inside a kind = "dir" entry. Nothing in
// spwn.toml says an entry is Postgres; IsCluster recognises one, so a fork can CHECKPOINT it first and remove the
// clone's postmaster.pid (PRD 005).
//
// spwn assumes no particular database (design §10, decision 18): there is no Postgres-specific entry kind, and
// everything here is an optimization or a fix-up for a directory spwn copies anyway.
//
// It must never log a connection string or store one anywhere.
package pg
