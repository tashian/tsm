package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"tsm/internal/client"
	"tsm/internal/paths"

	"github.com/spf13/cobra"
)

// tsmConfig is the local CLI-side config file. It holds settings that are
// purely client-side (e.g., when to phone home for version checks). Vault
// settings (vaultConfig) live in the daemon vault instead.
type tsmConfig struct {
	UpdateCheck              bool `json:"update_check"`
	UpdateCheckIntervalHours int  `json:"update_check_interval_hours"`
}

// vaultConfig holds the settings stored in the daemon vault, read and written
// via the vault.config RPC methods.
type vaultConfig struct {
	TTLSeconds int   `json:"ttl_seconds"`
	LockOnAway *bool `json:"lock_on_away"`
}

// lockOnAway reports whether the vault locks on screen lock and system sleep.
// A daemon that predates the setting omits it and always locks.
func (v vaultConfig) lockOnAway() bool {
	return v.LockOnAway == nil || *v.LockOnAway
}

func getVaultConfig(c client.Caller) (vaultConfig, error) {
	var cfg vaultConfig
	err := c.Call("vault.config.get", nil, &cfg)
	return cfg, err
}

// setVaultConfig changes one vault setting and returns the resulting config.
func setVaultConfig(c client.Caller, key string, value any) (vaultConfig, error) {
	var cfg vaultConfig
	err := c.Call("vault.config.set", map[string]any{key: value}, &cfg)
	return cfg, err
}

var defaultConfig = tsmConfig{
	UpdateCheck:              true,
	UpdateCheckIntervalHours: 24,
}

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "View or set configuration",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runConfigView()
		},
	}

	setCmd := &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Set a config value",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runConfigSet(args[0], args[1])
		},
	}

	getCmd := &cobra.Command{
		Use:   "get <key>",
		Short: "Get a config value",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runConfigGet(args[0])
		},
	}

	cmd.AddCommand(setCmd, getCmd)
	return cmd
}

func loadConfig() tsmConfig {
	cfg := defaultConfig
	data, err := os.ReadFile(paths.ConfigFile())
	if err != nil {
		return cfg
	}
	json.Unmarshal(data, &cfg)
	return cfg
}

func saveConfig(cfg tsmConfig) error {
	path := paths.ConfigFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

// parseTTLDuration parses a Go duration string and returns whole seconds.
// Sub-second durations and zero/negative values are rejected.
func parseTTLDuration(s string) (int, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("ttl must be a Go duration like '30m' or '1h': %w", err)
	}
	if d < time.Second {
		return 0, fmt.Errorf("ttl must be at least 1 second")
	}
	if d.Truncate(time.Second) != d {
		return 0, fmt.Errorf("ttl must be a whole number of seconds; got %s", d)
	}
	return int(d.Seconds()), nil
}

// formatTTLSeconds renders a seconds count as a Go duration string.
func formatTTLSeconds(seconds int) string {
	return (time.Duration(seconds) * time.Second).String()
}

func runConfigView() error {
	cfg := loadConfig()
	out := map[string]any{
		"client": cfg,
	}
	// Best-effort: include vault config if the daemon is running and unlocked.
	_ = withClient(func(c client.Caller) error {
		if vc, err := getVaultConfig(c); err == nil {
			out["vault"] = map[string]any{
				"ttl":          formatTTLSeconds(vc.TTLSeconds),
				"lock_on_away": vc.lockOnAway(),
			}
		}
		return nil
	})
	return printJSON(out)
}

func runConfigGet(key string) error {
	switch key {
	case "ttl":
		return withUnlockedClient(func(c client.Caller) error {
			vc, err := getVaultConfig(c)
			if err != nil {
				return handleError(err)
			}
			fmt.Println(formatTTLSeconds(vc.TTLSeconds))
			return nil
		})
	case "lock_on_away":
		return withUnlockedClient(func(c client.Caller) error {
			vc, err := getVaultConfig(c)
			if err != nil {
				return handleError(err)
			}
			fmt.Println(vc.lockOnAway())
			return nil
		})
	case "update_check":
		fmt.Println(loadConfig().UpdateCheck)
		return nil
	case "update_check_interval_hours":
		fmt.Println(loadConfig().UpdateCheckIntervalHours)
		return nil
	default:
		return fmt.Errorf("unknown config key: %s", key)
	}
}

func runConfigSet(key, value string) error {
	switch key {
	case "ttl":
		seconds, err := parseTTLDuration(value)
		if err != nil {
			return err
		}
		return withUnlockedClient(func(c client.Caller) error {
			vc, err := setVaultConfig(c, "ttl_seconds", seconds)
			if err != nil {
				return handleError(err)
			}
			if !jsonOutput() {
				fmt.Printf("ttl = %s\n", formatTTLSeconds(vc.TTLSeconds))
			}
			return nil
		})
	case "lock_on_away":
		v, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("lock_on_away must be true or false")
		}
		return withUnlockedClient(func(c client.Caller) error {
			vc, err := setVaultConfig(c, "lock_on_away", v)
			if err != nil {
				return handleError(err)
			}
			if !jsonOutput() {
				fmt.Printf("lock_on_away = %t\n", vc.lockOnAway())
			}
			return nil
		})
	case "update_check":
		v, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("update_check must be true or false")
		}
		cfg := loadConfig()
		cfg.UpdateCheck = v
		if err := saveConfig(cfg); err != nil {
			return err
		}
		if !jsonOutput() {
			fmt.Printf("%s = %s\n", key, value)
		}
		return nil
	case "update_check_interval_hours":
		v, err := strconv.Atoi(value)
		if err != nil || v < 1 {
			return fmt.Errorf("update_check_interval_hours must be a positive integer")
		}
		cfg := loadConfig()
		cfg.UpdateCheckIntervalHours = v
		if err := saveConfig(cfg); err != nil {
			return err
		}
		if !jsonOutput() {
			fmt.Printf("%s = %s\n", key, value)
		}
		return nil
	default:
		return fmt.Errorf("unknown config key: %s", key)
	}
}
