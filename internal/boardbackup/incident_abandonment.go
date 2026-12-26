// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"cmp"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"

	"github.com/agenxy/dibs/internal/incidentfloor"
)

func (b *custodyBoard) abandoned(generation uint64) *incidentfloor.SignedAbandonment {
	i, found := slices.BinarySearchFunc(b.Abandonments, generation, func(a incidentfloor.SignedAbandonment, n uint64) int {
		return cmp.Compare(a.Abandonment.Floor.Number, n)
	})
	if !found {
		return nil
	}
	return &b.Abandonments[i]
}

func (b *custodyBoard) retryGrant(a CustodyAuthorization) (incidentfloor.RestoreGrant, error) {
	last := b.Grants[len(b.Grants)-1]
	if b.abandoned(last.Floor.Number) != nil {
		return incidentfloor.RestoreGrant{}, errors.New("this restore grant was abandoned; prepare a new destination request")
	}
	if last.Fence != a.Fence || last.CredentialReview != a.CredentialReview ||
		!sameRetirement(last.Retirement, a.Retirement) {
		return incidentfloor.RestoreGrant{}, errors.New("retry the exact reserved grant and its attestations")
	}
	switch {
	case last.Abandoned != nil:
		if last.Abandoned.Floor.Number != a.AbandonGeneration || last.Abandoned.Fence != a.Previous || !a.AcceptOlder {
			return incidentfloor.RestoreGrant{}, errors.New(
				"retry the exact abandonment generation, previous fence and older-cut acknowledgement")
		}
	case a.AbandonGeneration != 0:
		return incidentfloor.RestoreGrant{}, errors.New(
			"this reserved grant did not abandon a prior generation; retry without --abandon-generation")
	}
	return last, nil
}

func (b *custodyBoard) nextGrantAbandonment(
	a CustodyAuthorization, key ed25519.PrivateKey,
) (*incidentfloor.Abandonment, error) {
	latest := b.highWater()
	if latest == 0 {
		if a.AbandonGeneration != 0 {
			return nil, errors.New("there is no reserved generation to abandon")
		}
		return nil, nil
	}
	recorded := b.abandoned(latest)
	if recorded == nil && a.Previous.Validate() != nil {
		return nil, errors.New("fence the previous destination and its supervisor with " +
			"--previous-fence, --previous-operator and --previous-reason")
	}
	if b.successor(latest) != nil {
		if a.AbandonGeneration != 0 {
			return nil, errors.New(
				"the latest generation already has a successor signer; authorize without --abandon-generation")
		}
		return nil, nil
	}
	if a.AbandonGeneration != latest {
		return nil, fmt.Errorf("generation %d has no enrolled successor signer; finish its enrollment or "+
			"use --abandon-generation %d after fencing the replacement and its supervisor", latest, latest)
	}
	if !a.AcceptOlder || a.Request.Archive.Generation >= latest {
		return nil, errors.New("use --accept-older-cut with an earlier enrolled archive; " +
			"all writes in the abandoned generation are lost")
	}
	if recorded != nil {
		fence := recorded.Abandonment.Fence
		if fence != a.Previous {
			return nil, fmt.Errorf("retry with the exact recorded abandonment fence and operator using "+
				"--previous-fence %q, --previous-operator %q and --previous-reason %q", fence.Mode, fence.Person, fence.Reason)
		}
		return &recorded.Abandonment, nil
	}
	previous, err := incidentfloor.SignRestore(b.Grants[len(b.Grants)-1], key)
	if err != nil {
		return nil, err
	}
	abandonment := incidentfloor.AbandonmentFor(previous, a.Previous)
	return &abandonment, nil
}

// Persist the signed abandonment before reserving the higher grant. If the
// second commit is interrupted, the old grant is already ineligible, and an
// exact retry can continue with the independently retained new checkpoint.
func persistAbandonment(
	state *custodyState, b *custodyBoard, grant incidentfloor.RestoreGrant,
	key ed25519.PrivateKey, checkpoint *string,
) error {
	if grant.Abandoned == nil || b.abandoned(grant.PriorNumber) != nil {
		return nil
	}
	signed, err := incidentfloor.SignAbandonment(*grant.Abandoned, key)
	if err != nil {
		return err
	}
	b.Abandonments = append(b.Abandonments, signed)
	// withCustodian matched this recorded canonical profile to its lock.
	if err := state.save(state.Profile); err != nil {
		return err
	}
	*checkpoint, err = state.checkpoint()
	return err
}

func (b *custodyBoard) checkAbandonmentHistory(seed []byte) error {
	key := ed25519.NewKeyFromSeed(seed)
	defer clear(key)
	pin := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	var prior uint64
	for _, item := range b.Abandonments {
		n := item.Abandonment.Floor.Number
		if n <= prior || n > uint64(len(b.Grants)) || b.successor(n) != nil {
			return errors.New("custody history has a conflicting abandoned generation or successor")
		}
		previous, err := incidentfloor.SignRestore(b.Grants[n-1], key)
		if err != nil {
			return err
		}
		if err := item.Verify(previous, pin); err != nil {
			return err
		}
		prior = n
	}
	return b.checkHigherGrantHistory()
}

func (b *custodyBoard) checkHigherGrantHistory() error {
	for _, grant := range b.Grants {
		recorded := b.abandoned(grant.PriorNumber)
		switch {
		case grant.Abandoned == nil && recorded == nil:
		case grant.Abandoned != nil && recorded != nil && *grant.Abandoned == recorded.Abandonment:
		default:
			return errors.New("higher grant does not match its prior signed abandonment")
		}
	}
	return nil
}
