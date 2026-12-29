package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"netsim/internal/api"
	"netsim/internal/dataplane"
	"netsim/internal/mcp"
	"netsim/internal/pool"
	"netsim/internal/runtime/qemu"
	"netsim/internal/sandbox"
	"netsim/internal/template"
)

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func defaultNicAgentPath() string {
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "netsim-nic-agent")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "./bin/netsim-nic-agent"
}

func main() {
	listenAddr := flag.String("listen", envOr("NETSIM_LISTEN", "0.0.0.0:18080"), "HTTP/REST/WS/MCP listen address")
	imagesDir := flag.String("images-dir", envOr("NETSIM_IMAGES_DIR", "./images"), "EVE-NG style images directory (containing templates/ and qemu/)")
	templatesDir := flag.String("templates-dir", envOr("NETSIM_TEMPLATES_DIR", ""), "Optional override for EVE-NG YAML templates dir (e.g. ./templates)")
	qemuDir := flag.String("qemu-dir", envOr("NETSIM_QEMU_DIR", ""), "Optional override for EVE-NG QEMU addons dir (e.g. /opt/unetlab/addons/qemu)")
	qemuBin := flag.String("qemu-bin", envOr("NETSIM_QEMU_BIN", ""), "Optional override for QEMU binary (e.g. qemu-system-x86_64)")
	dataDir := flag.String("data-dir", envOr("NETSIM_DATA_DIR", "./data"), "Runtime data directory for golden snapshots, warm pool, and sandboxes")
	nicAgent := flag.String("nic-agent", envOr("NETSIM_NIC_AGENT", defaultNicAgentPath()), "Path to static netsim-nic-agent binary for container verification hosts")
	tunnelIP := flag.String("tunnel-ip", envOr("NETSIM_TUNNEL_IP", "127.0.0.1"), "Reachable IP of this host for cross-host L2 UDP tunnels and Telnet")
	workersSpec := flag.String("workers", envOr("NETSIM_WORKERS", ""), "Optional comma-separated remote compute workers: 'worker1=http://10.0.0.20:18080'")
	idlePauseSec := flag.Int("idle-pause-sec", 0, "Optional default idle auto-pause seconds (QMP stop -> 0% CPU, auto-wakes <5ms on API/MCP call)")
	mcpStdio := flag.Bool("mcp-stdio", false, "Run MCP server on stdio instead of HTTP daemon")
	bakeSpec := flag.String("bake", "", "Optional: bake golden snapshots on startup and exit (e.g. 'huaweiar2200:2,huaweis5700:1')")
	bakePodSpec := flag.String("bake-pod", "", "Optional: bake ensp-pod Golden Pod Snapshots on startup and exit (e.g. 'huaweine8000:4:5')")
	forceBake := flag.Bool("force-bake", false, "Overwrite existing golden snapshots when --bake/--bake-pod is set")
	warmSpec := flag.String("warm", "", "Optional: warm pool targets on startup (e.g. 'huaweiar2200:2')")
	flag.Parse()

	if *qemuBin != "" {
		qemu.DefaultQemuBinary = *qemuBin
	}

	if *mcpStdio {
		log.SetOutput(os.Stderr)
	}

	if err := os.MkdirAll(*dataDir, 0755); err != nil {
		log.Fatalf("mkdir data-dir: %v", err)
	}

	tDir := *templatesDir
	if tDir == "" {
		tDir = filepath.Join(*imagesDir, "templates")
	}
	qDir := *qemuDir
	if qDir == "" {
		qDir = filepath.Join(*imagesDir, "qemu")
	}

	tplReg, err := template.NewRegistry(tDir, qDir)
	if err != nil {
		log.Fatalf("load templates: %v", err)
	}
	readyCnt := 0
	for _, t := range tplReg.List() {
		if t.Ready {
			readyCnt++
		}
	}
	log.Printf("[netsimd] loaded %d templates (%d ready) from templates=%s qemu=%s", len(tplReg.List()), readyCnt, tDir, qDir)

	panel := dataplane.NewPatchPanel()
	poolMgr := pool.NewManager(*dataDir, panel, tplReg)
	sbxMgr := sandbox.NewManager(*dataDir, *nicAgent, *tunnelIP, *idlePauseSec, panel, tplReg, poolMgr)

	// Register configured remote compute workers
	if *workersSpec != "" {
		for _, item := range strings.Split(*workersSpec, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			parts := strings.SplitN(item, "=", 2)
			if len(parts) == 2 {
				sbxMgr.RegisterWorker(strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), "")
				log.Printf("[netsimd] registered remote compute worker %s -> %s", parts[0], parts[1])
			}
		}
	}

	// One-shot bake CLI mode if requested
	if *bakeSpec != "" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer cancel()
		for _, item := range strings.Split(*bakeSpec, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			parts := strings.Split(item, ":")
			tplID := parts[0]
			slots := 1
			if len(parts) > 1 {
				var n int
				_, _ = os.Stdout.WriteString("")
				if _, err := parsePositiveInt(parts[1], &n); err == nil {
					slots = n
				}
			}
			for s := 0; s < slots; s++ {
				if !*forceBake && poolMgr.HasGoldenSnapshot(tplID, uint8(s)) {
					log.Printf("[bake] SKIP %s slot %02d (already baked; use --force-bake to rebuild)", tplID, s)
					continue
				}
				log.Printf("[bake] baking %s slot %02d...", tplID, s)
				meta, err := poolMgr.BakeSlot(ctx, tplID, uint8(s), 240*time.Second)
				if err != nil {
					log.Fatalf("[bake] %s slot %02d failed: %v", tplID, s, err)
				}
				log.Printf("[bake] OK %s slot %02d (boot=%.1fs, prompt=%q)", meta.TemplateID, meta.SlotIdx, meta.BootSecs, meta.Prompt)
			}
		}
		return
	}

	// One-shot Pod bake CLI mode if requested (e.g. --bake-pod "huaweine8000:4:5")
	if *bakePodSpec != "" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer cancel()
		for _, item := range strings.Split(*bakePodSpec, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			parts := strings.Split(item, ":")
			tplID := parts[0]
			count := 4
			picSlot := 0
			if len(parts) > 1 {
				_, _ = parsePositiveInt(parts[1], &count)
			}
			if len(parts) > 2 {
				_, _ = parsePositiveInt(parts[2], &picSlot)
			}
			log.Printf("[bake-pod] baking %s (count=%d, pic_slot=%d, force=%v)...", tplID, count, picSlot, *forceBake)
			meta, err := sbxMgr.BakePodSnapshot(ctx, tplID, count, picSlot, "local", *forceBake)
			if err != nil {
				log.Fatalf("[bake-pod] %s failed: %v", item, err)
			}
			log.Printf("[bake-pod] OK %s (nodes=%d, pic_slot=%d, boot=%.1fs)", meta.Name, meta.NodeCount, meta.PICSlot, meta.BootSecs)
		}
		return
	}

	// Optional startup warm pool
	if *warmSpec != "" {
		for _, item := range strings.Split(*warmSpec, ",") {
			parts := strings.Split(strings.TrimSpace(item), ":")
			if len(parts) == 2 {
				var n int
				if _, err := parsePositiveInt(parts[1], &n); err == nil {
					_ = poolMgr.SetWarmTarget(parts[0], n)
				}
			}
		}
	}

	mcpSrv := mcp.NewServer(sbxMgr)

	if *mcpStdio {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer cancel()
		defer sbxMgr.Shutdown()
		if err := mcpSrv.ServeStdio(ctx, os.Stdin, os.Stdout); err != nil {
			log.Fatalf("mcp stdio: %v", err)
		}
		return
	}

	httpSrv := &http.Server{
		Addr:    *listenAddr,
		Handler: api.NewServer(sbxMgr, mcpSrv),
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Printf("[netsimd] shutting down sandboxes & warm pool...")
		sbxMgr.Shutdown()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
	}()

	log.Printf("[netsimd] listening on http://%s (REST /api/v1/*, MCP POST /mcp)", *listenAddr)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http server: %v", err)
	}
}

func parsePositiveInt(s string, out *int) (int, error) {
	v := 0
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, os.ErrInvalid
		}
		v = v*10 + int(ch-'0')
	}
	*out = v
	return v, nil
}
