package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"mashi-go/data/db/daos"
	"mashi-go/data/network/apis"
	"mashi-go/data/repos"
	"mashi-go/services/balancer"
	"mashi-go/services/combiner"
	"mashi-go/services/detector"
	"mashi-go/services/discord"
	"mashi-go/services/server"
	"mashi-go/utils/config/constants"
	"mashi-go/utils/push"
)

const firebaseCredentialsFile = "firebase-adminsdk.json"

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// run wires everything together and serves until SIGINT/SIGTERM.
func run() error {
	_ = godotenv.Load() // a .env file is optional; real environment variables win

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	token := os.Getenv("DISCORD_TOKEN")
	if token == "" {
		return errors.New("DISCORD_TOKEN is not set")
	}

	// Database.
	users, err := daos.NewUserDao(ctx)
	if err != nil {
		return fmt.Errorf("user dao: %w", err)
	}
	images, err := daos.NewImageDao(ctx)
	if err != nil {
		return fmt.Errorf("image dao: %w", err)
	}
	history, err := daos.NewHistoryDao(ctx)
	if err != nil {
		return fmt.Errorf("history dao: %w", err)
	}

	// Remote APIs.
	httpClient := &http.Client{Timeout: 60 * time.Second}
	ipfs := apis.NewIpfsApi(httpClient)
	mashit := apis.NewMashitApi(httpClient)

	// Rendering: one Chrome, started now so the first request does not pay for it.
	pool := combiner.NewPool()
	defer pool.Close()
	if err := pool.WarmUp(ctx); err != nil {
		return fmt.Errorf("start chrome: %w", err)
	}
	renderer := combiner.New(pool, history, constants.PlaybackFps)

	repo := repos.NewImageRepo(renderer, images, ipfs)
	imageBalancer := balancer.NewImageBalancer(mashit, repo)
	animDetector := detector.NewAnimDetector(ipfs)

	// Firebase push notifications.
	notifier, err := push.New(ctx, firebaseCredentialsFile)
	if err != nil {
		return err
	}

	// Discord bot.
	bot, err := discord.New(token, ipfs, users, animDetector, imageBalancer)
	if err != nil {
		return err
	}
	if err := bot.Start(); err != nil {
		return err
	}
	defer bot.Close()

	log.Printf("listening on :%s", constants.ServerPort)
	return server.StartServer(ctx, server.Deps{
		Users:    users,
		Images:   images,
		History:  history,
		Repo:     repo,
		Balancer: imageBalancer,
		Bot:      bot,
		Push:     notifier,
	})
}
