// persona-carrier connects computers to a Persona Hub using a manager identity.
//
//persona:layer application
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/carrier"
)

func main() {
	hub := flag.String("hub", os.Getenv("PERSONA_CARRIER_HUB"), "Hub URL")
	token := flag.String("token", "", "manager token (defaults to PERSONA_CARRIER_TOKEN)")
	tokenFile := flag.String("token-file", os.Getenv("PERSONA_CARRIER_TOKEN_FILE"), "file containing the manager token")
	id := flag.String("id", cmp.Or(os.Getenv("PERSONA_CARRIER_ID"), "carrier"), "manager ID")
	config := flag.String("config", os.Getenv("PERSONA_CARRIER_CONFIG"), "manager.json path")
	database := flag.String("db-url", os.Getenv("PERSONA_CARRIER_DB_URL"), "optional carrier Postgres URL")
	flag.Parse()

	credential := *token
	if credential == "" && *tokenFile != "" {
		raw, err := os.ReadFile(*tokenFile)
		if err != nil {
			log.Fatal(err)
		}
		credential = string(raw)
	} else if credential == "" {
		credential = os.Getenv("PERSONA_CARRIER_TOKEN")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	o := carrier.Configure(*hub, strings.TrimSpace(credential), *id).
		WithConfigFile(*config).WithDatabaseURL(*database).WithLogf(log.Printf)
	if err := carrier.Run(ctx, o); err != nil {
		if errors.Is(err, bus.ErrSuperseded) {
			log.Printf("carrier: %v; standing by until stopped", err)
			<-ctx.Done()
			return
		}
		if !errors.Is(err, context.Canceled) {
			log.Fatal(err)
		}
	}
}
