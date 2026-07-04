package main

import (
	"log"

	"app-video/backend/internal/app"
)

func main() {
	server := app.NewServer(app.ConfigFromEnv())
	log.Fatal(server.ListenAndServe())
}
