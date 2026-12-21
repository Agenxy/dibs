# Network classifier fixtures

`mac-online.json` records native sysctl interface/route facts on the development
Mac, 2026-12-21. It intentionally retains only names, indices, eligibility flags
and address-family scope bits: no IP, MAC or gateway address, traffic or secrets.
`mac-awdl-llw-utun-only.json` filters that same observation to the recorded
virtual interfaces and their IPv6 defaults. No interface was switched off.
`mac-pro-online.json` records the same privacy-minimized native facts on the
Pro: en0 IPv4/IPv6 defaults coexist with the ineligible link-gateway bridge100
default and multiple tunnel defaults. The en0 defaults must still be found.

`mac-vm-bridge-only.json` is an explicit counterfactual based on the recorded
bridge0 identity, assigning it a usable address/default route so rejection
cannot pass merely because it has no route. The two Linux files are explicit
kernel-schema controls, not a claimed Linux-host observation. An independently
recorded Linux table was unavailable from the peer's held native seat. Hosted
Linux runs the real classifier against independent `/proc/net/route` and
`/proc/net/ipv6_route` decoding and logs kinds/verdict without addresses. Its
loopback-only fresh network namespace is a separate control: if namespaces are
denied, that half is explicitly skipped and not claimed proven. Until the
hosted job runs, Linux runtime remains unproven; wire/schema controls do not
replace it.

The old address-only production predicate returns online for the virtual-only,
bridge-only and no-default cases. The production classifier now requires an UP,
RUNNING, non-loopback/non-point-to-point ethernet interface, no virtual link kind
or known virtual interface name, a usable address of the route's family, and an
active, non-reject default route with a next hop. LAN-only without a default
gateway is deliberately suppressed. It is not proof of Internet connectivity.
