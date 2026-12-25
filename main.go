package main

import (
	"embed"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"log"
	"os"
	"syncplayer/internal/diagnostics"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	if forwardToRunningInstance(singleInstanceID, os.Args[1:]) {
		return
	}
	if e := diagnostics.Init(); e != nil {
		showStartupError(e)
		return
	}
	defer diagnostics.Close()
	app, e := NewApp()
	if e != nil {
		log.Print(e)
		showStartupError(e)
		return
	}
	wd, _ := os.Getwd()
	app.SetInitialLaunchArgs(os.Args[1:], wd)
	defer app.media.Close()
	if e := wails.Run(&options.App{
		Title:       "SyncPlayer",
		Width:       1360,
		Height:      860,
		MinWidth:    850,
		MinHeight:   650,
		AssetServer: &assetserver.Options{Assets: assets},
		OnStartup:   app.startup,
		OnShutdown:  app.shutdown,
		Bind:        []interface{}{app},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               singleInstanceID,
			OnSecondInstanceLaunch: app.onSecondInstance,
		},
		Windows: &windows.Options{
		Theme: windows.Dark,
		CustomTheme: &windows.ThemeSettings{
			DarkModeTitleBar:          0x232323,
			DarkModeTitleBarInactive:  0x232323,
			DarkModeTitleText:         0xc4c4c4,
			DarkModeTitleTextInactive: 0x999999,
			DarkModeBorder:            0x434241,
			DarkModeBorderInactive:    0x434241,
		},
	}}); e != nil {
		log.Print(e)
		showStartupError(e)
	}
}
