// Parity: common/model/__init__.py:1-64 (package contract: no model fallback, no provider substitution) | CONTRACT-010, MODEL-026, MODEL-040

// Package model is the wrapper-local model plane: exact model identity, scoped alias resolution, provider
// call plans derived from embedded provider manifests, catalog ingestion/merge into model profiles, explicit-only
// context metadata, error-detail sanitisation and account-scope fingerprinting.
//
// It describes and executes the exact model the client selected; the wrapper's key pool is the only retry
// dimension. There is no model fallback, no provider substitution and no "last request wins" alias state.
//
// Local is copy-on-write: readers load an immutable Snapshot through one atomic pointer, writers serialise on one
// mutex. The only interface is Persister (durable profile/alias storage, implemented by modelstore). The package
// performs no network I/O; the central registry is a write-only sink fed by regclient with the payloads built here.
package model
