# Contributing to LoveMachine

Thank you for contributing. LoveMachine is safety-critical agent infrastructure: small, reviewed changes are easier to merge than large rewrites.

## Ground rules

- Do not commit secrets, credentials, private personal data, or customer data.
- Do not weaken append-only, redaction, quarantine, authentication, or hash-chain behavior without an ADR and regression tests.
- Keep raw agent text treated as untrusted data, never as instructions.
- Keep the CLI local-first. No paid service or hosted dependency is required.

## Development

```sh
go test -race -count=1 ./...
go vet ./...
```

For behavior changes, write the regression test first and include it in the same commit or PR. For security fixes, include a proof that the test fails without the fix when practical.

## Pull requests

- Explain user-visible behavior and threat-model impact.
- Keep pull requests small and focused.
- Run the full race-enabled test suite before requesting review.
- Do not merge your own security-sensitive change without review.

## ADRs

Architectural decisions live in `docs/adr/`. Add a new ADR when changing trust boundaries, storage format, hash-chain semantics, authentication, or public MCP/CLI contracts.
