package main

import (
	"fmt"
	"os"
	"strings"
)

// version is overridden at release build time via -ldflags "-X main.version=...".
var version = "0.1.0-dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		return
	}

	switch os.Args[1] {
	case "run":
		if err := runCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "tel:", err)
			os.Exit(1)
		}
	case "trace":
		if err := inspectTrace(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "tel:", err)
			os.Exit(2)
		}
	case "replay":
		if err := replayTrace(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "tel:", err)
			os.Exit(2)
		}
	case "eval":
		if err := runEval(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "tel:", err)
			os.Exit(1)
		}
	case "workflow":
		if err := runWorkflowCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "tel:", err)
			os.Exit(1)
		}
	case "approval":
		if err := runApprovalCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "tel:", err)
			os.Exit(1)
		}
	case "pack":
		if err := packAgent(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "tel:", err)
			os.Exit(1)
		}
	case "bundle":
		if len(os.Args) < 3 || os.Args[2] != "verify" {
			fmt.Fprintln(os.Stderr, "tel: usage: tel bundle verify <agent.telpack>")
			os.Exit(2)
		}
		if err := verifyBundle(os.Args[3:]); err != nil {
			fmt.Fprintln(os.Stderr, "tel:", err)
			os.Exit(1)
		}
	case "version", "--version", "-v":
		fmt.Printf("tel %s\n", version)
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "tel: comando desconhecido %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func runCommand(args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println("Uso: tel run --config <agent.yaml|agent.json> [--input <texto>]")
		fmt.Println("Sem --input, lê o texto de stdin. Sem --config (ou com --stdio), usa o protocolo JSON-lines dos SDKs.")
		return nil
	}
	if hasConfigFlag(args) {
		return runConfiguredAgent(args)
	}
	if len(args) == 0 || len(args) == 1 && args[0] == "--stdio" {
		return runStdio()
	}
	return fmt.Errorf("usage: tel run [--stdio | --config <agent.yaml|agent.json> [--input <text>]]")
}

func hasConfigFlag(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--config" || strings.HasPrefix(arg, "--config=") {
			return true
		}
		if arg == "--input" {
			i++
		}
	}
	return false
}

func usage() {
	fmt.Println("tel — Telemetry & Typed Execution Layer for AI")
	fmt.Println("\nUso: tel <comando>")
	fmt.Println("\nComandos disponíveis:")
	fmt.Println("  version   Exibe a versão do CLI")
	fmt.Println("  run       Executa um agente via JSON-lines ou arquivo YAML/JSON")
	fmt.Println("            Uso: tel run --config <agent.yaml|agent.json> [--input <texto>]")
	fmt.Println("  trace     Exibe um snapshot de execução: tel trace <run_id>")
	fmt.Println("  replay    Reproduz eventos gravados sem chamar o provider: tel replay <run_id>")
	fmt.Println("  eval      Executa casos locais e compara saídas: tel eval <dataset.json>")
	fmt.Println("  workflow  Opera a fila PostgreSQL via JSON stdin: tel workflow")
	fmt.Println("  approval  Decide uma tool pendente: tel approval approve|deny <run_id> <call_id> [motivo]")
	fmt.Println("  pack      Empacota uma definição portátil: tel pack --config agent.yaml --output agent.telpack")
	fmt.Println("  bundle    Verifica a integridade: tel bundle verify agent.telpack")
	fmt.Println("  help      Exibe esta ajuda")
}
