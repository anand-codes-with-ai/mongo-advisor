// Command seed loads the test database and runs the bad workload.
//
//	go run ./deploy/seed [--uri URI]
package main

import (
	"context"
	"flag"
	"log"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/workload"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func main() {
	uri := flag.String("uri", "mongodb://localhost:27017/?directConnection=true", "MongoDB connection URI")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(*uri))
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()

	start := time.Now()
	if err := workload.Seed(ctx, client); err != nil {
		log.Fatal(err)
	}
	log.Printf("seeded %s in %s", workload.DB, time.Since(start).Round(time.Millisecond))
	start = time.Now()
	if err := workload.Run(ctx, client); err != nil {
		log.Fatal(err)
	}
	log.Printf("ran %d scenarios in %s", len(workload.Scenarios), time.Since(start).Round(time.Millisecond))
}
