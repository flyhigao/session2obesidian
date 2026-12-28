package app

import (
	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/source"
)

func scanOptionsForConfig(cfg *config.Config, excluded map[string]bool) source.ScanOptions {
	opts := source.ScanOptions{
		PiRoot:        cfg.Sources.PiRoot,
		DshHomes:      cfg.Sources.DshRoots(),
		ExcludedPaths: excluded,
	}
	for _, x := range cfg.Sources.ExtraSources {
		opts.ExtraRoots = append(opts.ExtraRoots, source.ExtraRoot{Agent: x.Agent, Root: x.Root})
	}
	return opts
}

func (a *App) scanOptions(excluded map[string]bool) source.ScanOptions {
	return scanOptionsForConfig(a.Cfg, excluded)
}

func (a *App) inventory(excluded map[string]bool) *model.Inventory {
	return a.sourceRegistry().DiscoverInventory(a.scanOptions(excluded))
}
