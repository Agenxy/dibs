# Post-quantum transport and signing

## Phase 1 TLS key exchange

Dibs application HTTPS requires TLS 1.3 with X25519MLKEM768. The pinned Go
1.27.5 toolchain supports this group and reports it in
`tls.ConnectionState.CurveID`. Dibs sets the group explicitly so that a
peer cannot fall back to a classical group.
[Go TLS configuration](https://pkg.go.dev/crypto/tls#Config).

| Path | Policy entry |
| --- | --- |
| Hub listener with a configured certificate or a board-issued renewing leaf, including the board, passkeys and file handlers | `cmd/dibd/renew.go` |
| Direct IP guest listener, including replacement leaves | `cmd/dibd/guest_tls.go` |
| Public hostname listener | `cmd/dibd/public.go`. Only an exact `acme-tls/1`-only offer enters certificate validation. Validation requires TLS 1.3, uses Go's default key exchange groups and closes after the handshake. |
| CLI, stdio bridge, host bridge, human relay and authenticated file transfers | `cmd/dibs/client_transport.go` through the shared board client |
| HTTPS invitation requests and their file bytes | `cmd/dibs/invitation_transport.go` |
| Direct IP guest bridge | `cmd/dibs/guest_bridge.go`, with its own pinned guest CA |
| Certificate inspection and public/guest reachability diagnostics | `cmd/dibs/trust.go` and `cmd/dibs/doctor_files.go` |

Owner-authenticated Unix IPC and loopback TCP remain outside TLS. The legacy
invitation-only loopback forward retains its existing plaintext warning. A
public proxy terminates its own TLS and forwards the public loopback listener.
The proxy must negotiate the hybrid group with first-party clients. Dibs
cannot make an independently configured proxy, browser, or harness require
the group. Update and ACME control-plane requests to third-party services
keep those services' TLS policies.

Clients limited to TLS 1.2 or offering only classical groups must be upgraded
before connecting to a strict listener. The previous Dibs tag, v0.0.19,
also pins Go 1.27.5 and leaves the group list at Go's defaults. Its default
TLS configuration offers the hybrid group. A build or process configured to
disable it must be upgraded or reconfigured. Native client and external proxy
support is separate from the Go handshake results.

## Phase 2 signing migration

Go 1.27.5 has `crypto/mldsa` and single-algorithm ML-DSA support in
`crypto/x509` and TLS. A hybrid signing design still has to specify how both
signatures are bound to the same statement, how both keys are provisioned,
and when a verifier must require both. Phase 1 changes key agreement only.
[NIST FIPS 204](https://csrc.nist.gov/pubs/fips/204/final).

| Material | Migration work |
| --- | --- |
| Fleet CA and renewing leaf, guest CA and IP-constrained leaf | Preserve classical trust and existing pins during an explicit parallel enrollment. Choose an interoperable hybrid certificate and handshake format before implementation. Test both chains, preservation of guest name constraints, deliberate key rotation, renewal and older verifiers. |
| Configured public certificates and ACME | Operator/CA policy owns certificate issuance. Verify CA, browser and issuance support for the selected hybrid certificate format before setting a requirement. |
| Human relay device signing key | Maintain the enrolled Secure Enclave P-256 key and its user authorization. Any second ML-DSA key needs a reviewed storage and unlock design, age and revocation rules, and a versioned envelope requiring both signatures once enrolled. Measure the actual platform support before committing to a key store. |
| MCP identity, registration and task handles | Agent/invite authentication uses bearer credentials and task handles use HMAC-SHA-256. Preserve those symmetric mechanisms. A new asymmetric identity proof would need its own versioned scheme and negotiation, without translating existing tokens into signatures. |
| Updates and release signatures | Sigstore certificates, verification bundles and TUF roots are external trust infrastructure. Keep the verified Sigstore path. A second publisher signature would need separately distributed trust roots, authenticated rotation, and a verifier policy that cannot silently downgrade after enrollment. |

Prototype paired verification on fixtures, then test the upgrade from existing
keys and clients. Measure certificate-chain and signature sizes on the hub,
guest and relay paths before selecting an interoperability policy.
