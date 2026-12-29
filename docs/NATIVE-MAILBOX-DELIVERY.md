# Native caller, several mailboxes

A managed Claude bridge may serve an extra mailbox or a replacement created
after the saved recovery nonce was rejected. That mailbox has its own logical
session scope: giving it the primary mailbox's UUID would change exclusive
session ownership. Its physical notice destination can nevertheless be the
same native caller's socket.

Previously these identities were conflated. The bridge subscribed using the
physical UUID, the server withheld a logically scoped mailbox's inbox, and the
self-wake claim still suppressed the daemon. Send receipts promised an open
route that could not announce the mail. Real stdio/socket fixtures reproduced
this on release base `add08db4` before the repair.

## Qualification and authority

The managed bridge qualifies a mailbox only after a successful lifecycle call
whose native hook principal it verified, with no `ChildID`. Both extra and
replacement mailboxes qualify; a genuine child does not. Qualification retains
the exact selected local board authority, token, logical scope and native
bridge PID/start. An unstamped call, another process, another host, and joined
profiles do not acquire this capability.

Before subscription and writes, the bridge checks its own native principal
lane, parent session, selected board authority and saved custody record. The
daemon independently checks the Unix connection's kernel peer incarnation,
native parent sidecar and current principal lane of that connection's board.
Ancestry does not establish the absence of `ChildID`: that check belongs to the
trusted managed bridge. A claimed PID, session or inbox-watch correlation label
does not establish either half.

The private `dibs/credentials/confirm-native-mailbox` control re-confirms the
retained qualification. Harness-supplied stdio frames cannot invoke it. The
server requires the independently verified native transport context and the
mailbox's own current token, incarnation, generation and logical scope. Only
then can a fresh subscription attach a self-wake claim. Subscription metadata
alone cannot create the hold. A normal daemon restart permits the still-live
qualified bridge to re-confirm without replaying a hook receipt, registering,
recovering a mailbox, rotating credentials or starting a model turn.

## Lifetime and presentation

Associations and physical delivery ownership are derived, subscription-lived
observations, never ledger/core session bindings. Token rotation, seat movement
or recreation, bridge/lane takeover, stream closure and explicit source-watch
release invalidate the old route and its suppression claim. A re-exec handoff
can retain qualification only for the same process incarnation and unchanged
authority/custody; an older handoff cannot implicitly gain it. Source-watch
release also removes buffered/carried eligibility; recovery's independent
contact and full idle-window rules remain unchanged.
Internal rechecks use the recorded agent ID, token, incarnation and generation
without counting as new credential contact. Closing the last route drops its
daemon-side native hold unless a newer authenticated confirmation is already
waiting for its replacement subscription. Cleanup is fenced by that derived
confirmation generation, so an old close cannot erase a pending renewal;
unrelated board activity cannot renew the recovery
clock of a released source. Ordinary authenticated requests still count.

Retained identity evidence has three outcomes: current, revoked or unknown.
An unreadable or incomplete sidecar, lane, board authority or credential store
permits no write but preserves the stream, cursor and original arrival. The
existing batch/reconnect timers retry after evidence becomes readable, without
a new event or registration; only a positive ownership/authority contradiction
revokes qualification. A retained negative offer is settled before another
refresh, so an un-settled reservation cannot silently spend the arrival.
The existing callback backs off from 200 ms to at most 30 seconds. Ten unknown
identity evaluations, and at least one minute of uncertainty, exhaust that
grace (about 111 seconds without new arrivals): the bridge surrenders its socket
claims through the existing release path and logs one warning, without adding
a timer. New mail triggers an early evaluation but does not reset the budget;
a clear result resets both budget and pacing. A refused connection, daemon 5xx
or unreadable response retains the arrival with the same slower retry, but
spends no identity budget: server unavailability is not identity evidence.
Primary mail can then be presented by the ordinary Stop fallback.
Companion mail remains unread, with an honest closed-route receipt: no fallback
permission is transferred and primary hooks do not widen. Readable evidence or
reconnect alone cannot reclaim the route. A later completed call from the same
verified native caller can requalify its own companion stream through normal
confirmation; socket-failure surrender remains non-reclaiming.

Each stream, digest and offer authenticates its own mailbox. The one socket
writer uses the verified physical host/session as the cohort reservation key.
Its request anchor is a qualified native member even if an unqualified child
sorts earlier; the anchor still grants no token another mailbox's text.
Refresh, write-boundary fencing and offer settlement exclude revoked members;
bounded notices name the mailboxes they actually contain. Neither one token nor
one primary hook grants another mailbox's text. A local release during refresh
invalidates the captured cohort before it can be written.
Surviving original arrivals are rebuilt through the same batch window, even
without another mail event; a no-write membership change spends no socket
failure retry. Failed-batch receipts remain attached to each live participant,
so releasing the first member cannot discard another member's original-cause
fence or authorize an unrelated retry.

Hooks remain primary-only in this change. They must not mark unseen companion
mail delivered or announced. An earlier busy primary notice cannot suppress a
new actionable companion item: the primary hook cannot carry it later. Exact
written-item deduplication still applies, and primary-turn evidence does not
consume a companion offer in another mailbox. `seat_status.session_route`
describes durable session reattachment, not whether this ephemeral companion
delivery exists.
The send receipt must not claim an available bridge route when its standing
cannot deliver. Older bridges retain their old behavior, except that a new
daemon refuses their mismatched claims and gives an honest receipt.
Conversely, a new bridge requires an affirmative private confirmation for a
companion: an older daemon's missing-method reply permits only the ordinary
logical-equals-physical primary route. Refusal opens no suppression claim and
logs an actionable diagnostic once per affected stream; reconnecting never
retains a claim from the old connection.
An older primary subscription must also retain its own admitted physical-owner
claim to receive delivery; a valid token and current core session alone cannot
keep it writing beside a new native owner. Its separate inbox/recovery watch
still requires explicit closure.

An ordinary joined stream may arrive before the host observation rebinds its
seat to that exact physical session. Its assertion remains subscription-lived
and pending, with no suppression or mailbox standing. The recorded rebind
re-evaluates its token, creation serial, credential generation, host, request
lifetime and physical peer/owner before activating it. An intervening move,
credential replacement, closed stream or newer native owner invalidates it.
This event-driven activation needs no timer or agent call; the same stream's
digest remains gated by its current standing before and after activation.
A valid pending joined stream can defer the existing first host-observation
contact decision, not deliver mail. An unknown reply, the existing probe timeout
or a disconnected host bridge ends that wait; it adds no timer or fallback route.

## Focused proof boundaries

The regression fixtures use actual stdio subprocesses, private boards and
session sockets, not model agents. They cover extra/replacement delivery,
primary-only hook non-consumption, a single physical batch, child/control-frame
refusal, old-bridge receipts, route revocation, queued release, native lane
ownership and daemon restart. These are local protocol/transport proofs, not
acceptance by a running Claude application, installation or release evidence.
