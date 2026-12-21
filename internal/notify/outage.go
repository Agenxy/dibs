// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package notify

import (
	"context"
	"encoding/hex"
	"fmt"
	"time"
)

// OutageTitle and OutageBody are the fixed passive macOS status notice.
const (
	OutageTitle = "Dibs is unreachable"
	OutageBody  = "Agents on this Mac can't send or receive messages. " +
		"They will reconnect on their own when Dibs is back."
)

func outageID(binding string) (string, error) {
	bytes, err := hex.DecodeString(binding)
	if err != nil || len(bytes) != 32 || hex.EncodeToString(bytes) != binding {
		return "", fmt.Errorf("outage notice needs one canonical profile binding")
	}
	return "dibs.system.outage." + binding, nil
}

func isOutageID(id string) bool {
	const prefix = "dibs.system.outage."
	if len(id) != len(prefix)+64 || id[:len(prefix)] != prefix {
		return false
	}
	_, err := outageID(id[len(prefix):])
	return err == nil
}

// OutageBanner posts only the fixed passive system notice, with existing OS
// authorization. It cannot request a permission dialog or borrow a mail serial.
// The caller must persist its one-attempt latch before calling this function.
func OutageBanner(binding string, receipt DeliveryReceipt) error {
	return OutageBannerContext(context.Background(), binding, receipt)
}

// OutageBannerContext is owned by the existing bridge's lifetime.
func OutageBannerContext(parent context.Context, binding string, receipt DeliveryReceipt) error {
	if err := parent.Err(); err != nil {
		return err
	}
	id, err := outageID(binding)
	if err != nil {
		return err
	}
	if ok, why := Reach(); !ok {
		return fmt.Errorf("outage notification unavailable: %s", why)
	}
	if err := parent.Err(); err != nil {
		return err
	}
	if goos == "linux" {
		body := "Agents on this computer can't send or receive messages. " +
			"They will reconnect on their own when Dibs is back."
		return BannerWithDeliveryReceipt(OutageTitle, "", body, receipt)
	}
	h := helper()
	if goos != "darwin" || h == "" {
		return ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	_, err = brokerNotification(ctx, h, brokerPost{ID: id, Title: OutageTitle, Excerpt: OutageBody}, receipt)
	if err == nil {
		err = ctx.Err()
	}
	return err
}

// WithdrawOutage requests best-effort cleanup of that system notice only.
// No new banner, reply window or agent/board message is created on recovery.
func WithdrawOutage(binding string) Cleanup {
	id, err := outageID(binding)
	if err != nil {
		return Cleanup{State: "failed", BestEffort: true, Error: err.Error()}
	}
	if goos != "darwin" || silenced() || helper() == "" {
		return Cleanup{State: "unsupported", BestEffort: true, Error: ErrUnsupported.Error()}
	}
	b, err := currentBroker(helper())
	if err == nil {
		b.mu.Lock()
		supported := b.systemNotices
		b.mu.Unlock()
		if !supported {
			err = fmt.Errorf("native notifier does not support system-notice cleanup")
		} else {
			err = b.send(brokerPost{Version: 1, Type: "withdraw-banner", ID: id})
		}
	}
	if err != nil {
		return Cleanup{State: "failed", BestEffort: true, Error: err.Error()}
	}
	return Cleanup{State: "requested", BestEffort: true}
}
