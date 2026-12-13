package main

import (
	"encoding/json"
	"fmt"
	"os"
	"syscall"
)

const configDir = "/mattermost/config/"

func run() error {
	config := os.Getenv("OSAI_MM_CONFIG_JSON")
	var sections map[string]json.RawMessage
	if json.Unmarshal([]byte(config), &sections) != nil || len(sections) == 0 {
		return fmt.Errorf("OSAI_MM_CONFIG_JSON must contain a Mattermost configuration object")
	}
	if err := os.WriteFile(configDir+"runtime.json", []byte(config), 0600); err != nil {
		return fmt.Errorf("cannot write Mattermost runtime configuration")
	}
	if ca := os.Getenv("OSAI_MM_POSTGRES_CA_PEM"); ca != "" {
		if err := os.WriteFile(configDir+"postgres-ca.pem", []byte(ca), 0600); err != nil {
			return fmt.Errorf("cannot write PostgreSQL CA file")
		}
	}
	os.Unsetenv("OSAI_MM_CONFIG_JSON")
	os.Unsetenv("OSAI_MM_POSTGRES_CA_PEM")
	binary := "/mattermost/bin/mattermost"
	return syscall.Exec(binary, []string{binary, "server", "--config", configDir + "runtime.json"}, os.Environ())
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
