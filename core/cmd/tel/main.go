package main

import (
	"fmt"
	"os"
)

const version = "0.1.0-dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		return
	}

	switch os.Args[1] {
	case "run":
		if err := runStdio(); err != nil {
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

func usage() {
	fmt.Println("tel — Telemetry & Typed Execution Layer for AI")
	fmt.Println("\nUso: tel <comando>")
	fmt.Println("\nComandos disponíveis:")
	fmt.Println("  version   Exibe a versão do CLI")
	fmt.Println("  run       Executa um agente via protocolo local JSON-lines")
	fmt.Println("  trace     Exibe um snapshot de execução: tel trace <run_id>")
	fmt.Println("  replay    Reproduz eventos gravados sem chamar o provider: tel replay <run_id>")
	fmt.Println("  eval      Executa casos locais e compara saídas: tel eval <dataset.json>")
	fmt.Println("  workflow  Opera a fila PostgreSQL via JSON stdin: tel workflow")
	fmt.Println("  help      Exibe esta ajuda")
}
