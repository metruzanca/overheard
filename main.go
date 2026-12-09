package main

import (
	"flag"
	"log"

	"github.com/metruzanca/overheard/internal/overheard"
)

func main() {
	sessionsDir := flag.String("sessions-dir", overheard.DefaultSessionsDir(), "directory that holds recorded sessions")
	modelsDir := flag.String("models-dir", overheard.DefaultModelsDir(), "directory that holds speech models")
	recordFor := flag.Duration("record", 0, "record for this duration without a UI, then exit")
	transcribeDir := flag.String("transcribe", "", "transcribe an existing session directory, then exit")
	hidden := flag.Bool("hidden", false, "start in the tray without opening the window")
	flag.Parse()

	app := overheard.New(*sessionsDir, *modelsDir)

	if *transcribeDir != "" {
		if err := app.Transcribe(*transcribeDir); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *recordFor > 0 {
		if err := app.Record(*recordFor); err != nil {
			log.Fatal(err)
		}
		return
	}
	app.RunGUI(*hidden)
}
