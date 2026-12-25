// Package config reads the settings from the environment.
package config

import (
	"cmp"
	"errors"
	"fmt"
)

type Config struct {
	DatabaseURL  string
	QueueURL     string
	PublicAddr   string
	InternalAddr string
}

// Load reports every missing setting at once, not only the first.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		DatabaseURL:  getenv("DATABASE_URL"),
		QueueURL:     getenv("QUEUE_URL"),
		PublicAddr:   cmp.Or(getenv("PUBLIC_ADDR"), ":8080"),
		InternalAddr: cmp.Or(getenv("INTERNAL_ADDR"), ":8081"),
	}
	var missing []error
	if c.DatabaseURL == "" {
		missing = append(missing, fmt.Errorf("DATABASE_URL is required"))
	}
	if c.QueueURL == "" {
		missing = append(missing, fmt.Errorf("QUEUE_URL is required"))
	}
	return c, errors.Join(missing...)
}
