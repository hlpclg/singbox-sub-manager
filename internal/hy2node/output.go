package hy2node

import (
	"fmt"
	"strconv"
	"strings"
)

// MinVersion is the fixed --min-version emitted in Hysteria2 registration
// commands (spec §6.2: first release supporting empty-center first publish).
const MinVersion = "v0.11.0"

// ShellQuote single-quotes s for verbatim POSIX shell inclusion.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RegisterParams are the substituted values for the Hysteria2 add template.
type RegisterParams struct {
	Server       string
	ListenPort   int
	Password     string
	ObfsPassword string
	SNI          string
	Name         string
}

// AddCommand renders spec §6.2's single-line executable add command.
func AddCommand(p RegisterParams) string {
	return fmt.Sprintf(
		"sudo proxyctl node add --publish --min-version %s --type hysteria2 --server %s --port %s --password %s --obfs-password %s --sni %s --name %s",
		MinVersion,
		ShellQuote(p.Server),
		ShellQuote(strconv.Itoa(p.ListenPort)),
		ShellQuote(p.Password),
		ShellQuote(p.ObfsPassword),
		ShellQuote(p.SNI),
		ShellQuote(p.Name),
	)
}

func EnableCommand(name string) string  { return nameOnlyCommand("enable", name) }
func DisableCommand(name string) string { return nameOnlyCommand("disable", name) }
func RemoveCommand(name string) string  { return nameOnlyCommand("remove", name) }

func nameOnlyCommand(verb, name string) string {
	return fmt.Sprintf("sudo proxyctl node %s --publish --min-version %s %s", verb, MinVersion, ShellQuote(name))
}

// Block is one pasteable output block with exactly one executable line.
type Block struct {
	LeadHint   string
	Purpose    string
	Command    string
	AltHint    string
	AltCommand string
}

// Render emits the paste block ending with a trailing newline.
func (b Block) Render() string {
	var lines []string
	if b.LeadHint != "" {
		lines = append(lines, "# "+b.LeadHint)
	}
	lines = append(lines, "# "+b.Purpose)
	lines = append(lines, b.Command)
	if b.AltCommand != "" {
		lines = append(lines, "# "+b.AltHint)
		lines = append(lines, "# "+b.AltCommand)
	}
	return strings.Join(lines, "\n") + "\n"
}

func InstallOutput(p RegisterParams) string {
	return Block{
		Purpose: "register this Hysteria2 node on the subscription center",
		Command: AddCommand(p),
	}.Render()
}

func ReinstallFromInstalledOutput(p RegisterParams) string {
	return Block{
		Purpose: "register or refresh this Hysteria2 node on the subscription center",
		Command: AddCommand(p),
	}.Render()
}

func ReinstallFromKeepIdentityOutput(p RegisterParams) string {
	return Block{
		Purpose:    "re-enable this Hysteria2 node on the subscription center",
		Command:    EnableCommand(p.Name),
		AltHint:    "or add it if it was removed from the subscription center:",
		AltCommand: AddCommand(p),
	}.Render()
}

func ShowInstalledOutput(p RegisterParams) string {
	return Block{
		Purpose: "register this Hysteria2 node on the subscription center",
		Command: AddCommand(p),
	}.Render()
}

func ShowKeepIdentityOutput(p RegisterParams) string {
	return Block{
		LeadHint:   "service is uninstalled (identity preserved); re-install before re-enabling",
		Purpose:    "disable this Hysteria2 node on the subscription center",
		Command:    DisableCommand(p.Name),
		AltHint:    "or remove it permanently from the subscription center:",
		AltCommand: RemoveCommand(p.Name),
	}.Render()
}

func UninstallKeepIdentityOutput(name string) string {
	return Block{
		Purpose:    "disable this Hysteria2 node on the subscription center",
		Command:    DisableCommand(name),
		AltHint:    "or remove it permanently from the subscription center:",
		AltCommand: RemoveCommand(name),
	}.Render()
}

func UninstallPurgeOutput(name string) string {
	return Block{
		Purpose: "remove this Hysteria2 node from the subscription center",
		Command: RemoveCommand(name),
	}.Render()
}
