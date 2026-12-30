package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"go.vipengele.org/httpclient"
	"go.vipengele.org/oauth"
)

// The examples have no output to check, so `go test` compiles them and does not run them: they would
// open a browser.
func ExampleClient_SignIn() {
	client, err := oauth.New(oauth.Config{
		AuthorizationURL: "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:         "https://oauth2.googleapis.com/token",
		RevocationURL:    "https://oauth2.googleapis.com/revoke",
		ClientID:         "example.apps.googleusercontent.com",
		Scopes:           []string{"openid", "email"},
		// Google issues a refresh token only with both.
		AuthParams: map[string]string{"access_type": "offline", "prompt": "consent"},
	}, oauth.WithClientSecret("the secret Google gives a desktop app"))
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	tokens, err := client.SignIn(ctx, func(ctx context.Context, authorizationURL string) error {
		// The URL is a process argument here, which the other accounts of the machine can read.
		return exec.CommandContext(ctx, "/usr/bin/open", authorizationURL).Run()
	})

	var denied *oauth.AuthorizationError
	if errors.As(err, &denied) {
		fmt.Println("the sign-in was refused")

		return
	}

	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(tokens.RefreshToken != "")
}

func ExampleClient_TokenSource() {
	client, err := oauth.New(oauth.Config{
		AuthorizationURL: "https://provider.example/authorize",
		TokenURL:         "https://provider.example/token",
		ClientID:         "example",
	})
	if err != nil {
		fmt.Println(err)

		return
	}

	source, err := client.TokenSource("the stored refresh token",
		oauth.WithOnRefreshToken(func(_ context.Context, _ string) {
			// Store the token in place of the old one.
		}),
		oauth.WithOnRefused(func(_ context.Context, err *httpclient.TokenRefusedError) {
			if err.Code == "invalid_grant" {
				fmt.Println("sign in again")
			}
		}))
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// Without this, a program that exits during a renewal can lose the new refresh token.
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer stopCancel()

		_ = source.Stop(stopCtx)
	}()

	auth, err := httpclient.OAuth2(source)
	if err != nil {
		fmt.Println(err)

		return
	}

	api, err := httpclient.New(httpclient.WithBaseURL("https://api.example"), httpclient.WithFilter(auth))
	if err != nil {
		fmt.Println(err)

		return
	}

	body, err := api.Get("/me").Text(ctx)
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(len(body))
}
