# Hybrid TLS for Beacon remote access

Implemented locally, pending review/release/deployment. This protects the agent-to-gateway connection only. It does not establish post-quantum protection for browsers, the edge-to-origin path, Home Assistant's local connection, camera media, authentication or experimental VPN routing.

## Configure

The default `compatible` policy retains Go's maintained TLS defaults and interoperability. It may negotiate hybrid TLS, conventional TLS, or explicit loopback development HTTP. Its diagnostics report the actual result.

To require hybrid TLS for the remote-access cloud channels:

```sh
beacon cloud transport-policy require-hybrid
beacon restart
beacon status --json
```

This writes `cloud_tls_policy: require-hybrid` in the device configuration. Restart is required to apply it to every channel: existing control/tunnel/terminal sockets are not retroactively renegotiated. Do not treat saving configuration as proof of the current sockets' protection. The local status snapshot reports the policy and evidence per channel.

`require-hybrid` requires TLS 1.3 and Go's `X25519MLKEM768` group. Certificate-chain and hostname validation remain enabled. Session resumption is disabled. No fallback to conventional TLS or plaintext occurs on failure or reconnect. Incompatible peers, loopback HTTP, invalid policy values and a conflicting `GODEBUG=tlsmlkem=0` cause explicit errors. No custom cryptographic implementation or handshake was added.

Rollback is an explicit choice:

```sh
beacon cloud transport-policy compatible
beacon restart
```

If a manually edited configuration is invalid, repair `cloud_tls_policy` and `cloud_url` in the local configuration first. Remove conflicting runtime options before loading a strict configuration. Keep a working local administration path before enabling strict mode remotely.

## Coverage and diagnostics

Policy wiring covers:

- Master heartbeat HTTP requests.
- Master control WebSocket (including unlock/enrollment commands).
- Service tunnel WebSocket, including reconnects.
- Browser-terminal agent WebSocket. Terminal commands must target the configured gateway origin before credentials are sent.

`beacon status --json` and the existing local `/api/status` endpoint include `cloud_transport`. Each attempted channel has a bounded, process-local observation with `leg: agent_to_gateway`, policy, state, protection, connection generation, timestamp, TLS version, negotiated group, resumed flag and whether strict policy was enforced.

HTTP `state: observed` describes a dated request observation, not an always-live session. WebSockets use `connected`; release clears TLS evidence and changes the state to `disconnected`. Failed connections show `unknown` protection. A resumed connection is not labeled as a newly observed hybrid exchange. Older disconnect callbacks cannot clear a newer channel's evidence. At most 64 channel entries are retained.

The snapshot contains no endpoint URLs, credentials, query tokens or peer response bodies. WebSocket connection errors are redacted. Explicit policy changes are audited; repeated strict connection failures produce one audit event per consecutive failure streak/channel, reset after a successful connection. Ordinary reads do not create audit records.

Diagnostics stay on the existing local status surface; this slice does not publish a cloud badge or add a backend schema/API. Default local-dashboard binding is unchanged. Normal loopback status HTTP is separate from the cloud policy.

## Limits and verification

Experimental VPN routing/control, application health checks, third-party provider calls, software update downloads and the agent's upstream-service HTTP(S) transport retain their existing behavior. They must not be described as covered by this policy. No VPN removal or expansion is included.

Unlock proofs, passkeys, grants, expiry and device-side authorization retain their existing rules. Cloudflare and BeaconInfra remain intermediaries for relay traffic. TLS 1.3 alone is not evidence of hybrid negotiation.

Validation uses local Go TLS fixtures: HTTPS/WSS hybrid acceptance, conventional-only and TLS 1.2 strict refusal before application credentials, certificate verification, redirect refusal, reconnect policy, cancellation, proxy support, session-resumption settings, config validation, redaction and bounded audit/diagnostics. Caller-level tests cover strict plaintext refusal in heartbeat, control, tunnel and terminal paths. Existing unlock/grant tests are run unchanged.

Production verification remains pending: record deployed agent/connector/ingress versions and negotiated evidence for each network leg. Test the owner's Home Assistant/camera from the intended client and network; a working dashboard does not prove a separate camera media path has the same transport protection. No production settings were changed for this implementation.

## Implementation record — 2026-12-28

Original source inspected at `ce3d562b4baa6bbe7e157a0d7d9a90e2a3297f0c`; implementation is maintained on a separate branch, preserving the owner's original working tree. Existing Go TLS, HTTP and Gorilla WebSocket implementations are reused directly. No external application code or custom cryptography was copied.

Container validation uses `golang:1.26.11-alpine`: `go test ./...`, race tests for cloud/identity/tunnel/terminal/master/CLI, and `go vet` for those changed packages. See the implementation PR for the final rebased commit and validation outcome. No production handshake, hardware camera session or Cloudflare setting was verified here.

Follow-up validation — 2026-12-29: the exact CI linter (`golangci-lint v2.11.3`) reports zero issues after handling CLI output errors and applying its test/style conventions. Terminal destinations are rebuilt from the configured gateway origin, retaining only the command's session path/query; the affected-package race tests pass. CI's bootstrap E2E assertion about `BEACON_DEPLOY_COMMAND` also fails on the unchanged main baseline; it is separate from transport negotiation and is not suppressed by this change.

The follow-up vulnerability scan identified existing HTTP runtime findings [GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052), [GO-2026-7051](https://pkg.go.dev/vuln/GO-2026-7051) and [GO-2026-7049](https://pkg.go.dev/vuln/GO-2026-7049). The agent minimum Go version, CI/release/dependency workflows and E2E build image now pin Go 1.26.12, which includes the corresponding standard-library fixes. Final tests, affected-package race checks, vet, lint and vulnerability scanning are rerun with the patched toolchain. This updates the agent build; it does not deploy or change the separately maintained BeaconInfra runtime.

Final local result on Go 1.26.12: the full suite, affected-package race checks, vet and exact CI linter passed (`0 issues`). `govulncheck ./...` exited successfully with zero affected symbols and zero imported-package findings; it still lists five findings in required modules that this code does not appear to call. The known main-branch bootstrap E2E assertion remains separate and unchanged.
