package main

import (
	"context"
	"fmt"
)

const (
	refundBeforeConfirmation = "refund-before-confirmation"
	paymentRefunded          = "payment.refunded"
)

func refundEventID(orderID int) string {
	return fmt.Sprintf("evt_%d_refunded", orderID)
}

func (d *paymentDemo) runScenario(ctx context.Context, o order, scenario string) error {
	if scenario != refundBeforeConfirmation {
		return d.runRecovery(ctx, o, scenario)
	}

	refund := o.notification
	refund.Type = paymentRefunded
	refund.EventID = refundEventID(o.OrderID)
	request, err := d.notificationRequest(ctx, refund, "")
	if err != nil {
		return err
	}
	result := d.send(request)
	if result.Status != "HTTP 204" {
		return fmt.Errorf("deliver refund: %s", result.Status)
	}

	confirmation, err := d.recordDelivery(ctx, o, "")
	if err != nil {
		return err
	}
	if confirmation.Status != "HTTP 204" && confirmation.Status != "HTTP 200" {
		return fmt.Errorf("deliver late confirmation: %s", confirmation.Status)
	}
	return nil
}
