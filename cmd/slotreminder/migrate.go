package main

import (
	"context"
	"fmt"

	"github.com/jihoon42/slot-reminder-server/internal/config"
	"github.com/jihoon42/slot-reminder-server/internal/migrate"
)

func runMigrate(ctx context.Context, cfg *config.Config, args []string) error {
	if len(args) != 1 {
		return errUsage
	}
	sqlDB, err := migrate.OpenSQL(cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer sqlDB.Close()

	switch args[0] {
	case "up":
		return migrate.Up(ctx, sqlDB)
	case "down":
		return migrate.Down(ctx, sqlDB)
	case "reset":
		return migrate.Reset(ctx, sqlDB)
	case "status":
		return migrate.Status(ctx, sqlDB)
	case "version":
		v, err := migrate.Version(ctx, sqlDB)
		if err != nil {
			return err
		}
		fmt.Println(v)
		return nil
	default:
		return errUsage
	}
}
