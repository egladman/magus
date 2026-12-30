package main

import (
	"context"
	"log"
	"os"

	"github.com/egladman/magus/libs/analyzer/golang"
)

func main() {
	if err := golang.Run(context.Background(), os.Stdin, os.Stdout); err != nil {
		log.Fatal(err)
	}
}
