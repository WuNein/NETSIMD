package sandbox

import (
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
)

// MobaXtermOptions customizes the generated MobaXterm .mxtsessions bookmark file.
type MobaXtermOptions struct {
	LocalHost  string // LAN IP for local nodes (default: inferred from request Host or tunnelIP)
	RemoteHost string // Optional override for remote worker nodes (default: keep access.telnet host)
	SSHUser    string // SSH username for container docker-exec sessions (default $NETSIM_SSH_USER / $USER / "root")
	SSHPort    int    // SSH port for container docker-exec sessions (default 22)
	RootFolder string // Root bookmark folder name (default: sandbox name)
	Font       string // Terminal font (default "Consolas")
	FontSize   int    // Terminal font size (default 10)
	Syntax     string // Syntax coloring: none, standard, unix, cisco (default), perl, sql
}

// ExportMobaXterm generates a Windows CRLF MobaXterm .mxtsessions bookmark file
// grouped by device template (and Containers-SSH for Docker containers).
func ExportMobaXterm(topo *TopologySnapshot, opts MobaXtermOptions) []byte {
	if opts.LocalHost == "" {
		opts.LocalHost = "127.0.0.1"
	}
	if opts.SSHUser == "" {
		if u := strings.TrimSpace(os.Getenv("NETSIM_SSH_USER")); u != "" {
			opts.SSHUser = u
		} else if u := strings.TrimSpace(os.Getenv("USER")); u != "" {
			opts.SSHUser = u
		} else {
			opts.SSHUser = "root"
		}
	}
	if opts.SSHPort <= 0 {
		opts.SSHPort = 22
	}
	if opts.RootFolder == "" {
		opts.RootFolder = topo.Name
		if opts.RootFolder == "" {
			opts.RootFolder = topo.SandboxID
		}
	}
	if opts.Font == "" {
		opts.Font = "Consolas"
	}
	if opts.FontSize <= 0 {
		opts.FontSize = 10
	}
	if opts.Syntax == "" {
		opts.Syntax = "cisco"
	}

	syntaxMap := map[string]int{
		"none":     0,
		"standard": 1,
		"unix":     2,
		"cisco":    3,
		"perl":     4,
		"sql":      5,
	}
	syntaxID, ok := syntaxMap[strings.ToLower(opts.Syntax)]
	if !ok {
		syntaxID = 3 // cisco
	}

	termTail := func(backspaceDel int) string {
		return fmt.Sprintf(
			"#%s%%%d%%0%%0%%-1%%15%%236,236,236%%30,30,30%%180,180,192%%"+
				"0%%-1%%0%%%%xterm%%-1%%-1%%_Std_Colors_0_%%80%%24%%0%%%d%%-1%%<none>%%%%0%%%d%%-1#0# #-1",
			opts.Font, opts.FontSize, syntaxID, backspaceDel,
		)
	}

	nodeHost := func(n NodeView) string {
		if n.Worker != "" && n.Worker != "local" {
			if opts.RemoteHost != "" {
				return opts.RemoteHost
			}
			if n.Access.Telnet != "" {
				if h, _, err := net.SplitHostPort(n.Access.Telnet); err == nil && h != "" && h != "127.0.0.1" && h != "0.0.0.0" && h != "localhost" {
					return h
				}
			}
			return opts.LocalHost
		}
		// Local node: explicit opts.LocalHost always wins (avoids guessing which server NIC to use)
		if opts.LocalHost != "" && opts.LocalHost != "127.0.0.1" && opts.LocalHost != "0.0.0.0" {
			return opts.LocalHost
		}
		if n.Access.Telnet != "" {
			if h, _, err := net.SplitHostPort(n.Access.Telnet); err == nil && h != "" && h != "0.0.0.0" {
				return h
			}
		}
		return opts.LocalHost
	}

	nodes := make([]NodeView, len(topo.Nodes))
	copy(nodes, topo.Nodes)
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })

	groups := make(map[string][]string)
	for _, n := range nodes {
		h := nodeHost(n)
		var entry string
		if n.Access.Telnet != "" {
			_, port, err := net.SplitHostPort(n.Access.Telnet)
			if err != nil {
				parts := strings.Split(n.Access.Telnet, ":")
				port = parts[len(parts)-1]
			}
			entry = fmt.Sprintf("%s= #98#1%%%s%%%s%%%%%%2%%%%%%%%%%0%%0%%%%1080%%%s", n.ID, h, port, termTail(1))
		} else if n.Access.ExecMode == "docker_exec" {
			cmd := fmt.Sprintf("docker exec -it netsim-%s-%s sh", topo.SandboxID, n.ID)
			entry = fmt.Sprintf("%s= #109#0%%%s%%%d%%%s%%%%-1%%-1%%%s%%%%0%%0%%0%%%%%%-1%%0%%0%%0%%%%1080%%%%0%%0%%1%s",
				n.ID, h, opts.SSHPort, opts.SSHUser, cmd, termTail(0))
		} else {
			continue
		}

		grp := n.Template
		if grp == "" {
			grp = "other"
		}
		if n.Driver == "container" {
			grp = "Containers-SSH"
		}
		groups[grp] = append(groups[grp], entry)
	}

	lines := []string{
		"[Bookmarks]",
		fmt.Sprintf("SubRep=%s", opts.RootFolder),
		"ImgNum=41",
	}

	if len(groups) == 1 {
		for _, entries := range groups {
			lines = append(lines, entries...)
		}
	} else {
		grpNames := make([]string, 0, len(groups))
		for g := range groups {
			grpNames = append(grpNames, g)
		}
		sort.Strings(grpNames)
		for idx, g := range grpNames {
			lines = append(lines, "")
			lines = append(lines, fmt.Sprintf("[Bookmarks_%d]", idx+1))
			lines = append(lines, fmt.Sprintf("SubRep=%s\\%s", opts.RootFolder, g))
			lines = append(lines, "ImgNum=42")
			lines = append(lines, groups[g]...)
		}
	}

	return []byte(strings.Join(lines, "\r\n") + "\r\n")
}
