package push

import (
	"context"
	"fmt"
	"strings"

	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/messaging"
	"google.golang.org/api/option"
)

// Notifier sends Firebase Cloud Messaging notifications to the mobile app.
// A nil *Notifier is valid and sends nothing.
type Notifier struct {
	client *messaging.Client
}

// New initialises Firebase from a service-account JSON file.
func New(ctx context.Context, credentialsFile string) (*Notifier, error) {
	app, err := firebase.NewApp(ctx, nil, option.WithCredentialsFile(credentialsFile))
	if err != nil {
		return nil, fmt.Errorf("firebase: init app: %w", err)
	}
	client, err := app.Messaging(ctx)
	if err != nil {
		return nil, fmt.Errorf("firebase: messaging client: %w", err)
	}
	return &Notifier{client: client}, nil
}

// MashupReady tells the app that a mashup was generated. The app must subscribe to the
// wallet's topic (the wallet address in lower case).
func (n *Notifier) MashupReady(ctx context.Context, wallet, imageType string) error {
	if n == nil {
		return nil
	}
	_, err := n.client.Send(ctx, &messaging.Message{
		Topic: strings.ToLower(wallet),
		Notification: &messaging.Notification{
			Title: "Mashup Ready! 🎉",
			Body:  "You can download/share it on history tab",
		},
		APNS: &messaging.APNSConfig{
			Headers: map[string]string{"apns-priority": "10"},
			Payload: &messaging.APNSPayload{Aps: &messaging.Aps{Sound: "default"}},
		},
		Data: map[string]string{
			"walletId": wallet,
			"type":     imageType,
		},
	})
	if err != nil {
		return fmt.Errorf("firebase: send to %s: %w", wallet, err)
	}
	return nil
}
