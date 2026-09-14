// Package intra is the client for the 42 intra API (api.intra.42.fr).
//
// It owns everything that touches the intra: the OAuth code exchange and
// refresh, the application rate limit (2 requests/s and 1200/h per app, see
// Limiter), pagination, error classification and the decoding of the intra's
// JSON into plain Go values with normalised units. The rest of the server
// never builds an intra URL or looks at a raw response.
//
// One Client per process, one token per user: Client.WithToken binds a user's
// access token and returns a Source, the read-only view the sync engine and the
// login flow use. Fixture implements Source from JSON captured by
// tools/intra-probe (anonymised copies live in testdata/), so engine tests run
// without a network.
//
// Everything the probe verified is documented next to the code that depends
// on it (docs/data-model.md §9, docs/architecture.md §6).
package intra
