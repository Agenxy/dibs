// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// HiveLink returns the private local record, without contacting either peer.
func (e *Engine) HiveLink(ctx context.Context, id string) (core.BoardLink, error) {
	res, err := e.query(ctx, func() core.Result {
		link := e.state.BoardLinks[id]
		if link.Hive == nil || link.Hive.Revoked {
			return core.Result{"error": core.BoardLinkError()}
		}
		return core.Result{"link": link}
	})
	if err != nil {
		return core.BoardLink{}, err
	}
	link, _ := res["link"].(core.BoardLink)
	return link, nil
}

// HiveLinkReceipt exposes only a previously admitted generation to its
// authenticated initiator. Looking for the receipt never changes queue state.
func (e *Engine) HiveLinkReceipt(ctx context.Context, id, pin string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		link := e.state.BoardLinks[id]
		if link.Issuer || link.Hive == nil || link.Hive.Revoked || link.PeerPin != pin {
			return core.Result{"error": core.BoardLinkError()}
		}
		if !link.Ready && time.Now().Unix() >= link.Hive.Offer.ExpiresAt {
			return core.Result{"error": core.BoardLinkError()}
		}
		return core.Result{"id": id, "receipt_serial": link.Hive.ReceiptSerial}
	})
}
