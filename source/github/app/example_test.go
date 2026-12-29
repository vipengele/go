package app_test

import (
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
