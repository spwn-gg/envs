// Package drivers defines how the engine starts, stops, pauses and inspects a
// service, whatever runs it.
//
// Responsibility: the Driver interface the engine consumes and the Runtime
// wrapper around the docker CLI that the container and compose drivers share.
// Concrete drivers live in the subpackages process, container, compose and
// external.
//
// Invariants:
//   - Every container spwn creates carries the label spwn.env=<id>, so doctor
//     can find and reconcile it.
//   - Pause and Resume act on the whole service (process group or container)
//     so a quiesce plan can freeze an env in one step.
//   - Status is a read; it never changes the service.
//   - Containers are driven through the docker CLI (Podman compatible), not
//     the Engine API, and never Docker-in-Docker.
//
// Drivers must never allocate ports, write the registry, or read spwn.toml;
// they receive a fully resolved Service.
package drivers
