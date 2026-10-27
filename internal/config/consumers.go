package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

type Consumer struct {
	ID       string
	Route    string
	TokenEnv string
	Token    string
}

type consumerDeclaration struct {
	ID       string `json:"id"`
	Route    string `json:"route"`
	TokenEnv string `json:"tokenEnv"`
}

type consumerDocument struct {
	Consumers []consumerDeclaration `json:"consumers"`
}

// LoadConsumers resolves the immutable origin routing table and its tokens at startup.
func LoadConsumers(path string, lookup Lookup) ([]Consumer, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open consumer config: %w", err)
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var document consumerDocument
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("decode consumer config: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("decode consumer config: multiple JSON values")
	}
	if len(document.Consumers) == 0 {
		return nil, errors.New("consumer config requires at least one consumer")
	}

	seen := make(map[string]struct{}, len(document.Consumers))
	consumers := make([]Consumer, 0, len(document.Consumers))
	for i, declaration := range document.Consumers {
		if strings.TrimSpace(declaration.ID) == "" {
			return nil, fmt.Errorf("consumer %d requires id", i)
		}
		if _, exists := seen[declaration.ID]; exists {
			return nil, fmt.Errorf("duplicate consumer id %q", declaration.ID)
		}
		seen[declaration.ID] = struct{}{}

		route, err := url.Parse(declaration.Route)
		if err != nil || route.Host == "" ||
			(route.Scheme != "http" && route.Scheme != "https") {
			return nil, fmt.Errorf("consumer %q requires an absolute http or https route", declaration.ID)
		}
		if route.User != nil {
			return nil, fmt.Errorf("consumer %q route must not contain credentials", declaration.ID)
		}
		if strings.TrimSpace(declaration.TokenEnv) == "" {
			return nil, fmt.Errorf("consumer %q requires tokenEnv", declaration.ID)
		}
		token, present := lookup(declaration.TokenEnv)
		if !present || token == "" {
			return nil, fmt.Errorf("consumer %q token env %s is required", declaration.ID, declaration.TokenEnv)
		}
		consumers = append(consumers, Consumer{
			ID: declaration.ID, Route: declaration.Route,
			TokenEnv: declaration.TokenEnv, Token: token,
		})
	}
	return consumers, nil
}
