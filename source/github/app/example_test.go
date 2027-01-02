package app_test

import (
	"context"
	"fmt"
	"os"

	"go.vipengele.org/github"
	"go.vipengele.org/github/app"
)

func ExampleApp_Installation() {
	key, err := os.ReadFile("app.private-key.pem")
	if err != nil {
		fmt.Println(err)

		return
	}

	bot, err := app.New("my-tool/1.0", "Iv1.0123456789abcdef", key)
	if err != nil {
		fmt.Println(err)

		return
	}

	installation, err := bot.Installation("octo-org", "octo-repo",
		app.WithRepositories("octo-repo"),
		app.WithPermissions(map[string]string{"contents": "read", "pull_requests": "write"}))
	if err != nil {
		fmt.Println(err)

		return
	}

	client, err := github.NewClient("my-tool/1.0", installation)
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(client != nil)
}

func ExampleApp_Installations() {
	key, err := os.ReadFile("app.private-key.pem")
	if err != nil {
		fmt.Println(err)

		return
	}

	bot, err := app.New("my-tool/1.0", "Iv1.0123456789abcdef", key)
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx := context.Background()

	installations, err := bot.Installations(ctx, github.ListOptions{})
	if err != nil {
		fmt.Println(err)

		return
	}

	for _, info := range installations {
		if !info.SuspendedAt.IsZero() {
			continue
		}

		installation, err := bot.InstallationByID(info.ID)
		if err != nil {
			fmt.Println(err)

			return
		}

		client, err := github.NewClient("my-tool/1.0", installation)
		if err != nil {
			fmt.Println(err)

			return
		}

		repositories, err := client.InstallationRepositories(ctx, github.ListOptions{})
		if err != nil {
			fmt.Println(err)

			return
		}

		fmt.Println(info.Account.Login, len(repositories))
	}
}

func ExampleInstallation_Token() {
	key, err := os.ReadFile("app.private-key.pem")
	if err != nil {
		fmt.Println(err)

		return
	}

	bot, err := app.New("my-tool/1.0", "Iv1.0123456789abcdef", key)
	if err != nil {
		fmt.Println(err)

		return
	}

	installation, err := bot.Installation("octo-org", "octo-repo",
		app.WithPermissions(map[string]string{"contents": "read"}))
	if err != nil {
		fmt.Println(err)

		return
	}

	// The token is for a program that authenticates by itself, such as git.
	token, expiry, err := installation.Token(context.Background())
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(token != "", expiry)
}
