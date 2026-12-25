package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/joho/godotenv"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/edgegrid/edgegrid/internal/blob"
	"github.com/edgegrid/edgegrid/internal/job"
	"github.com/edgegrid/edgegrid/internal/node"
	"github.com/edgegrid/edgegrid/internal/profile"
	"github.com/edgegrid/edgegrid/internal/tailscaleapi"
	"github.com/edgegrid/edgegrid/internal/tui/app"
	"github.com/edgegrid/edgegrid/internal/tui/dashboard"
)

func main() {
	_ = godotenv.Load()

	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "logs":
			runLogs(os.Args[2:])
			return
		case "profile":
			runProfile(os.Args[2:])
			return
		case "up":
			runNode()
			return
		case "dashboard":
			runDashboard()
			return
		case "job":
			runJob(os.Args[2:])
			return
		case "-h", "--help", "help":
			usage()
			return
		}
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(1)
	}

	usage()
	os.Exit(1)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: edgegrid <up|dashboard|logs|profile|job> [args]")
	fmt.Fprintln(os.Stderr, "  up         bring this node onto the tailnet and block until interrupted")
	fmt.Fprintln(os.Stderr, "  dashboard  bring this node up and open the terminal dashboard")
	fmt.Fprintln(os.Stderr, "  logs       tail this node's log file")
	fmt.Fprintln(os.Stderr, "  profile    list | use <name> | current")
	fmt.Fprintln(os.Stderr, "  job        send --dir <folder> [--kind name] [--env python:3.12] -- <command...> — run a folder's command on the first online peer that accepts it; --env python:3.12 runs it in a uv-built env from the folder's requirements.txt")
}

// joins the tailnet and runs the node until it's stopped, e.g. with Ctrl-C
func runNode() {
	cfg := profile.LoadConfig()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	nodeAgent, closeLog, err := node.NewWithLogging(ctx, cfg, nil, false)
	if err != nil {
		log.Fatalf("failed to initialize EdgeGrid agent: %v", err)
	}
	defer closeLog()
	defer nodeAgent.Close()
	blob.New(nodeAgent)
	jobs := job.New(nodeAgent, cfg.JobCheckWorkers)
	defer jobs.Close() // runs before nodeAgent.Close, so no job outlives the database
	jobs.Start(ctx)

	fmt.Printf("node %s up on %s — ctrl+c to stop\n", nodeAgent.NodeID(), nodeAgent.TailscaleIP())
	runForeground(ctx, nodeAgent)
}

// starts the node and waits until a signal or the node itself stops it
func runForeground(ctx context.Context, nodeAgent *node.Node) {
	stopped := make(chan error, 1)
	go func() { stopped <- nodeAgent.Start(ctx) }()

	select {
	case err := <-stopped:
		if err != nil {
			log.Printf("EdgeGrid agent stopped: %v", err)
		}
	case <-ctx.Done():
		log.Println("received shutdown signal")
	}
}

// joins the tailnet like runNode, then shows the TUI
// logs go only to the file while the TUI is on screen
func runDashboard() {
	// the welcome screen runs before LoadConfig, so picking a profile still picks the data folder
	// once the node is up, switching profile needs a full restart (execRestart)
	choice, err := app.RunWelcome()
	if err != nil {
		fmt.Fprintf(os.Stderr, "welcome screen: %v\n", err)
		os.Exit(1)
	}
	switch choice.Action {
	case app.WelcomeQuit:
		return
	case app.WelcomeLogs:
		runLogs(nil)
		return
	}

	cfg := profile.LoadConfig()

	// a join key typed on the join screen, used only if --ts-authkey and TS_AUTHKEY are empty
	// it must be set before boot, since tsnet reads the key partway through starting
	if choice.AuthKey != "" && cfg.TailscaleAuthKey == "" {
		cfg.TailscaleAuthKey = choice.AuthKey
	}

	// the first node has nobody to give it a join key, so make one with this profile's Tailscale API login
	// or browser login would join it untagged under a person's account, and other nodes wouldn't see it
	// if making the key fails, fall back to browser login, never stop
	if cfg.TailscaleAuthKey == "" && !profile.HasJoined(cfg.DataDir) {
		if selfClient := tailscaleapi.LoadCredentials(cfg.DataDir); selfClient != nil {
			minted, err := selfClient.CreateKey()
			if err != nil {
				log.Printf("warning: could not mint this node a self-key, falling back to interactive login: %v", err)
			} else {
				cfg.TailscaleAuthKey = minted.Key
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	nodeAgent, closeLog, err := app.RunBoot(ctx, cfg)
	if err != nil {
		log.Fatalf("failed to initialize EdgeGrid node: %v", err)
	}
	if nodeAgent == nil {
		return // cancelled from the boot screen
	}
	if closeLog != nil {
		defer closeLog()
	}
	defer nodeAgent.Close()
	files := blob.New(nodeAgent)
	jobs := job.New(nodeAgent, cfg.JobCheckWorkers)
	defer jobs.Close() // runs before nodeAgent.Close, so no job outlives the database
	jobs.Start(ctx)

	// the dashboard needs peer discovery running too, like runForeground does for runNode
	go func() {
		if err := nodeAgent.Start(ctx); err != nil {
			log.Printf("discovery: %v", err)
		}
	}()

	tsClient := tailscaleapi.LoadCredentials(cfg.DataDir)
	lc, err := nodeAgent.LocalClient()
	if err != nil {
		log.Printf("warning: tsnet local client unavailable, Peers tab will show an error: %v", err)
	}
	// use the profile name read together with DataDir, not profile.Active() again
	// another edgegrid process may switch profiles in between, and the label would be wrong
	a := app.New(nodeAgent.NodeID(), nodeAgent.TailscaleIP(), cfg.DataDir, cfg.ProfileName, nodeAgent.TailscaleHostname(), tsClient, lc, files.Send, func() []dashboard.Transfer {
		live := files.Transfers()
		out := make([]dashboard.Transfer, 0, len(live))
		for _, t := range live {
			out = append(out, dashboard.Transfer{
				Direction: string(t.Direction),
				Peer:      t.Peer,
				Frac:      t.Progress.Frac(),
				BytesDone: t.Progress.BytesDone,
				Total:     t.Progress.BytesTotal,
				Verifying: t.Progress.Verifying,
				Done:      t.Done,
				Err:       t.Err,
				Started:   t.Started,
			})
		}
		return out
	}).WithTrust(dashboard.TrustFuncs{List: files.TrustedPeers, Set: files.SetTrust}).
		WithHistory(dashboard.HistoryFuncs{Totals: files.HistoryTotals, Recent: files.RecentTransfers}).
		WithJobs(dashboardJobs(jobs, nodeAgent.DB()))

	p := tea.NewProgram(a, tea.WithAltScreen())
	finalModel, err := p.Run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "tui error: %v\n", err)
		os.Exit(1)
	}

	if finalApp, ok := finalModel.(app.App); ok {
		if profileName, restart := finalApp.WantsRestart(); restart {
			execRestart(profileName)
			return // only reached if the exec itself failed
		}
	}
}

// restarts as `edgegrid dashboard` after "/profile <name>" switches profile
// the node ID, tailnet session and log file are tied to the old data folder, so only a restart works
// --data-dir is dropped, or it would win again and quietly undo the switch
func execRestart(profileName string) {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "restart for profile %q failed: %v\n", profileName, err)
		return
	}

	cleanArgs := stripFlag(os.Args[2:], "--data-dir")
	newArgv := append([]string{exe, "dashboard"}, cleanArgs...)

	var newEnv []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "DATA_DIR=") {
			newEnv = append(newEnv, kv)
		}
	}

	if err := syscall.Exec(exe, newArgv, newEnv); err != nil {
		fmt.Fprintf(os.Stderr, "restart for profile %q failed: %v\n", profileName, err)
	}
}

// removes a flag and its value from args, e.g. "--data-dir x" or "--data-dir=x"
func stripFlag(args []string, flag string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == flag {
			i++ // skip its value
			continue
		}
		if strings.HasPrefix(a, flag+"=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

// runs `edgegrid profile list|use <name>|current`, e.g. edgegrid profile use primary
func runProfile(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: edgegrid profile <list|use|current> [name]")
		os.Exit(1)
	}
	switch args[0] {
	case "list":
		names, err := profile.List()
		if err != nil {
			fmt.Fprintf(os.Stderr, "listing profiles: %v\n", err)
			os.Exit(1)
		}
		active := profile.Active()
		for _, n := range names {
			marker := "  "
			if n == active {
				marker = "* "
			}
			fmt.Println(marker + n)
		}
	case "current":
		if a := profile.Active(); a != "" {
			fmt.Println(a)
		} else {
			fmt.Println("(none — using ./data)")
		}
	case "use":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: edgegrid profile use <name>")
			os.Exit(1)
		}
		if err := profile.Use(args[1]); err != nil {
			fmt.Fprintf(os.Stderr, "switching profile: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("active profile set to %q\n", args[1])
	default:
		fmt.Fprintf(os.Stderr, "unknown profile subcommand %q\n", args[0])
		os.Exit(1)
	}
}

// prints the end of the log file, the last 200 lines unless -n says otherwise, e.g. edgegrid logs -n 50
// it goes through profile.TailLog so every log reader agrees on where logs are
func runLogs(args []string) {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	dataDir := fs.String("data-dir", "", "directory for node identity and log files (default ./data)")
	n := fs.Int("n", 200, "number of lines to show")
	_ = fs.Parse(args)

	out, err := profile.TailLog(profile.ResolveDataDir(*dataDir), *n)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reading logs: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(out)
}
