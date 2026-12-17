package ine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// Login makes sure the client holds a working JWT. A cached token is reused
// while INE still accepts it; otherwise the client logs in with the
// credentials.
func (c *Client) Login(ctx context.Context) error {
	if _, token := c.currentToken(); token != "" {
		resp, err := c.send(ctx, request{url: c.ep.UAA + "/uaa/auth/state/status", auth: true}, token)
		switch {
		case err == nil && resp.status == http.StatusOK:
			c.log.Successf("Logged in! (reusing the saved session token)")
			return nil
		case err == nil:
			c.log.Infof("The saved session token is no longer valid (HTTP %d), logging in again", resp.status)
		case ctx.Err() != nil:
			return ctx.Err()
		default:
			c.log.Warnf("Could not check the saved session token (%v), logging in again", err)
		}
	}
	return c.loginWithCredentials(ctx)
}

// loginWithCredentials logs in with the username and password.
func (c *Client) loginWithCredentials(ctx context.Context) error {
	if c.creds.Username == "" || c.creds.Password == "" {
		return errors.New("no INE credentials configured")
	}
	body := map[string]string{"username": c.creds.Username, "password": c.creds.Password}
	r := request{method: http.MethodPost, url: c.ep.UAA + "/uaa/mobile/authenticate", body: body}
	resp, err := c.send(ctx, r, "")
	if err != nil {
		return fmt.Errorf("logging in: %w", err)
	}
	switch resp.status {
	case http.StatusOK:
		token, err := bearerToken(resp.body)
		if err != nil {
			return fmt.Errorf("logging in: %w (does the account require multi-factor authentication?)", err)
		}
		c.setToken(token)
		c.log.Successf("Logged in!")
		return nil
	case http.StatusTooManyRequests:
		return errors.New("too many login attempts (HTTP 429): wait a few minutes and try again")
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity:
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(resp.body, &e)
		if e.Error.Code == "username_or_password_invalid" {
			return ErrInvalidCredentials
		}
		return fmt.Errorf("there was an issue logging in: %w", statusError(r, resp))
	default:
		return fmt.Errorf("there was an issue logging in: %w", statusError(r, resp))
	}
}

// refresh replaces the token after a request using the token of generation
// seenGen was rejected. If another request refreshed it meanwhile, refresh
// does nothing. When INE refuses to refresh the token, it logs in again.
func (c *Client) refresh(ctx context.Context, seenGen int) error {
	c.authMu.Lock()
	defer c.authMu.Unlock()
	gen, token := c.currentToken()
	if gen != seenGen {
		return nil
	}
	c.log.Infof("Fetching refresh token..")
	r := request{method: http.MethodPost, url: c.ep.UAA + "/uaa/auth/refresh-token", auth: true}
	resp, err := c.send(ctx, r, token)
	if err == nil && resp.status == http.StatusOK {
		if newToken, perr := bearerToken(resp.body); perr == nil {
			c.setToken(newToken)
			c.log.Successf("Got refresh token!")
			return nil
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.log.Warnf("There was an issue refreshing the token, doing the login request instead!")
	return c.loginWithCredentials(ctx)
}

func (c *Client) currentToken() (gen int, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tokenGen, c.token
}

func (c *Client) setToken(token string) {
	c.mu.Lock()
	c.token = token
	c.tokenGen++
	c.mu.Unlock()
	if c.saveToken != nil {
		if err := c.saveToken(token); err != nil {
			c.log.Warnf("Could not save the session token: %v", err)
		}
	}
}

// bearerToken extracts data.tokens.data.Bearer from a login or refresh response.
func bearerToken(body []byte) (string, error) {
	var r struct {
		Data struct {
			Tokens struct {
				Data struct {
					Bearer string `json:"Bearer"`
				} `json:"data"`
			} `json:"tokens"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return "", fmt.Errorf("unexpected response: %w", err)
	}
	if r.Data.Tokens.Data.Bearer == "" {
		return "", errors.New("no bearer token in the response")
	}
	return r.Data.Tokens.Data.Bearer, nil
}
