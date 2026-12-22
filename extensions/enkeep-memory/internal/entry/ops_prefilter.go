package entry

import (
	"sort"
)

const (
	opsBitCommand uint8 = 1 << iota
	opsBitInfra
	opsBitZH
	opsBitScopeInfra

	opsBitAll = opsBitCommand | opsBitInfra | opsBitZH | opsBitScopeInfra
)

// opsRunbookPrefilter is an immutable, ASCII-case-insensitive Aho-Corasick
// automaton compiled once at init. Every branch of opsRunbookCommandRe,
// opsRunbookInfraRe, opsRunbookZHRe, and opsScopeInfraRe has either a
// mathematically guaranteed literal substring in the automaton or an inline
// byte-level check (IPv4:port), so bit k == 0 guarantees regex k cannot match.
type opsRunbookPrefilter struct {
	rootNext [256]uint16
	nodes    []acNode
}

var opsPrefilter = compileOpsRunbookPrefilter()

func compileOpsRunbookPrefilter() *opsRunbookPrefilter {
	type patGroup struct {
		bit  uint8
		pats []string
	}
	groups := []patGroup{
		{
			bit: opsBitCommand,
			pats: []string{
				"git", "gh", "ssh", "scp", "rsync", "docker", "kubectl", "helm",
				"npm", "yarn", "cargo", "test", "vet", "build", "run", "mod", "fmt",
				"python", "pytest", "curl", "wget", "brew", "apt", "systemctl",
				"launchctl", "tmux", "simctl", "adb", "gradle", "make", "jq", "sed",
				"awk", "lsof", "pkill", "crontab", "sqlite3", "psql", "xcodegen",
				"~/", "/tmp/", "/etc/", "/usr/", "/var/", "/opt/", "/home/", "/users/",
				"--",
				".sh", ".py", ".go", ".json", ".yaml", ".yml", ".toml", ".env",
				".plist", ".service", ".sql", ".xcstrings", ".xcodeproj",
				"_key", "_token", "_url", "_host", "_port", "_dir", "_path",
				"_env", "_home", "_config", "_secret",
				"origin/main", "origin/master", "worktree", "squash", "cherry-pick",
			},
		},
		{
			bit: opsBitInfra,
			pats: []string{
				"localhost:", "127.0.0.1",
				"wsl", "vps", "nas", "ec2", "s3", "rds", "k8s", "kubernetes",
				"nginx", "caddy", "systemd", "vpn", "wireguard", "cdn",
				"postgres", "redis", "mysql", "mongodb", "mini", "ubuntu",
				"debian", "centos", "alpine", "jump", "bastion",
				"host-", "host_", "node-", "node_", "server-", "server_",
				"box-", "box_", "vm-", "vm_", "machine-", "machine_",
				"runner-", "runner_", "db-", "db_", "proxy-", "proxy_",
				"gateway-", "gateway_",
				"codex", "claude", "opencode", "cursor", "aider", "copilot",
				"password", "keychain", "mcp", "webhook", "oauth", "jwt",
				"grpc", "websocket", "http", "limit", "api", "graphql",
				"cron", "launchd", "testflight", "deriveddata", "connect",
			},
		},
		{
			bit: opsBitZH,
			pats: []string{
				"部署到", "部署脚本", "vps", "门禁", "构建机", "测试机", "预发机",
				"定时脚本", "端口转发", "跳板机", "容器镜像", "镜像升级", "轮换密钥",
				"限流", "分流", "改配置前", "工作树", "推分支", "拉取仓库", "环境变量",
				"合并脚本", "squash",
			},
		},
		{
			bit: opsBitScopeInfra,
			pats: []string{
				"host-", "host_", "node-", "node_", "server-", "server_",
				"box-", "box_", "vm-", "vm_", "machine-", "machine_",
				"runner-", "runner_", "db-", "db_", "redis-", "redis_",
				"pg-", "pg_", "postgres-", "postgres_", "mysql-", "mysql_",
				"proxy-", "proxy_", "gateway-", "gateway_", "cli-", "cli_",
				"script-", "script_", "service-", "service_", "api-", "api_",
				"bot-", "bot_",
				"主机", "节点", "服务器", "跳板机", "测试机", "预发机", "构建机",
				"门禁机", "容器", "数据库", "脚本", "网关", "端口", "仓库", "镜像",
				"命令行", "终端", "代理",
			},
		},
	}

	nodes := make([]acNode, 1, 1024)
	findEdge := func(state uint16, b byte) (uint16, bool) {
		for _, e := range nodes[state].edges {
			if e.b == b {
				return e.next, true
			}
		}
		return 0, false
	}
	addEdge := func(state uint16, b byte, next uint16) {
		nodes[state].edges = append(nodes[state].edges, acEdge{b: b, next: next})
	}

	for _, g := range groups {
		for _, p := range g.pats {
			if p == "" {
				continue
			}
			cur := uint16(0)
			for i := 0; i < len(p); i++ {
				b := asciiLowerByte(p[i])
				if nxt, ok := findEdge(cur, b); ok {
					cur = nxt
					continue
				}
				nxt := uint16(len(nodes))
				nodes = append(nodes, acNode{})
				addEdge(cur, b, nxt)
				cur = nxt
			}
			nodes[cur].mask |= g.bit
		}
	}

	for i := range nodes {
		if len(nodes[i].edges) > 1 {
			sort.Slice(nodes[i].edges, func(a, b int) bool {
				return nodes[i].edges[a].b < nodes[i].edges[b].b
			})
		}
	}

	pf := &opsRunbookPrefilter{nodes: nodes}
	queue := make([]uint16, 0, len(nodes))
	for _, e := range nodes[0].edges {
		pf.rootNext[e.b] = e.next
		nodes[e.next].fail = 0
		queue = append(queue, e.next)
	}
	for head := 0; head < len(queue); head++ {
		u := queue[head]
		for _, e := range nodes[u].edges {
			v := e.next
			f := nodes[u].fail
			for f != 0 {
				if nxt, ok := findEdge(f, e.b); ok {
					f = nxt
					break
				}
				f = nodes[f].fail
			}
			if f == 0 {
				f = pf.rootNext[e.b]
			}
			nodes[v].fail = f
			nodes[v].mask |= nodes[f].mask
			queue = append(queue, v)
		}
	}
	pf.nodes = nodes
	return pf
}

func (pf *opsRunbookPrefilter) step(state uint16, b byte) uint16 {
	for state != 0 {
		edges := pf.nodes[state].edges
		if len(edges) <= 6 {
			for i := range edges {
				if edges[i].b == b {
					return edges[i].next
				}
				if edges[i].b > b {
					break
				}
			}
		} else {
			lo, hi := 0, len(edges)
			for lo < hi {
				mid := int(uint(lo+hi) >> 1)
				if edges[mid].b < b {
					lo = mid + 1
				} else {
					hi = mid
				}
			}
			if lo < len(edges) && edges[lo].b == b {
				return edges[lo].next
			}
		}
		state = pf.nodes[state].fail
	}
	return pf.rootNext[b]
}

// scan returns a bitmask of ops-runbook regexes that may match s. Any unset bit
// guarantees the corresponding regex cannot match s. Falls back to opsBitAll if
// s contains Unicode characters (U+017F long s, U+212A Kelvin sign) that RE2
// (?i) folds onto ASCII letters.
func (pf *opsRunbookPrefilter) scan(s string) uint8 {
	var state uint16
	var mask uint8
	var hasDot, hasDigitColonDigit bool
	n := len(s)
	for i := 0; i < n; i++ {
		b := s[i]
		// Guard Unicode (?i) ASCII-folding edge cases:
		//   U+017F (ſ) = 0xC5 0xBF -> folds to 's'/'S'
		//   U+212A (K) = 0xE2 0x84 0xAA -> folds to 'k'/'K'
		if b == 0xC5 && i+1 < n && s[i+1] == 0xBF {
			return opsBitAll
		}
		if b == 0xE2 && i+2 < n && s[i+1] == 0x84 && s[i+2] == 0xAA {
			return opsBitAll
		}
		if b == '.' {
			hasDot = true
		} else if b == ':' && i > 0 && i+1 < n && s[i-1] >= '0' && s[i-1] <= '9' && s[i+1] >= '0' && s[i+1] <= '9' {
			hasDigitColonDigit = true
		}
		lb := asciiLowerByte(b)
		if state == 0 {
			state = pf.rootNext[lb]
		} else {
			state = pf.step(state, lb)
		}
		if state != 0 {
			if m := pf.nodes[state].mask; m != 0 {
				mask |= m
				if mask == opsBitAll {
					return opsBitAll
				}
			}
		}
	}
	if hasDot && hasDigitColonDigit {
		mask |= opsBitInfra
	}
	return mask
}
