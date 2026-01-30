package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"iter"
	"math/rand"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	defaultScriptsPath = "/opt/antithesis/test/v1"
	defaultMaxDelay    = 10 * time.Second
)

// CommandType represents the type of test command.
type CommandType string

const (
	CommandTypeFirst           CommandType = "first"
	CommandTypeParallelDriver  CommandType = "parallel_driver"
	CommandTypeSerialDriver    CommandType = "serial_driver"
	CommandTypeSingletonDriver CommandType = "singleton_driver"
	CommandTypeAnytime         CommandType = "anytime"
	CommandTypeEventually      CommandType = "eventually"
	CommandTypeFinally         CommandType = "finally"
)

// TestCommand represents a single test command to execute.
type TestCommand struct {
	Path     string
	Type     CommandType
	TestName string
	Name     string
}

// TestSuite contains all commands organized by type.
type TestSuite struct {
	First      []TestCommand
	Drivers    []TestCommand // parallel, serial, singleton combined for simplified execution
	Anytime    []TestCommand
	Eventually []TestCommand
	Finally    []TestCommand
	Unknown    []string // executable files that don't match any known pattern
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("test-arranger", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `test-arranger - simplified Antithesis test composer

Usage: test-arranger [flags] [path]

Executes test scripts from a directory following the Antithesis test composer
naming convention (<test_name>/<type>_<command>). If no path is given, uses
%s.

Flags:
`, defaultScriptsPath)
		fs.PrintDefaults()
	}
	once := fs.Bool("once", false, "execute each driver once instead of looping randomly")
	maxDelay := fs.Duration("max-delay", defaultMaxDelay, "maximum delay between commands")
	emitSetupComplete := fs.Bool("emit-setup-complete", true, "emit setup complete event")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Determine scripts path
	var scriptsPath string
	switch fs.NArg() {
	case 0:
		scriptsPath = defaultScriptsPath
		if _, err := os.Stat(scriptsPath); errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s not found, please provide a path", scriptsPath)
		}
	case 1:
		scriptsPath = fs.Arg(0)
	default:
		return fmt.Errorf("expected one argument, got %d", fs.NArg())
	}

	suite, err := readTests(scriptsPath)
	if err != nil {
		return fmt.Errorf("reading tests: %w", err)
	}

	fmt.Printf("Loaded %d first, %d driver, %d anytime, %d eventually, %d finally commands from %s\n",
		len(suite.First), len(suite.Drivers), len(suite.Anytime),
		len(suite.Eventually), len(suite.Finally), scriptsPath)

	for _, path := range suite.Unknown {
		fmt.Fprintf(os.Stderr, "Skipping unknown executable: %s\n", path)
	}

	// Check if we're in Antithesis environment
	if output := os.Getenv("ANTITHESIS_OUTPUT_DIR"); output != "" {
		fmt.Println("ANTITHESIS_OUTPUT_DIR is set, waiting for SIGINT...")
		if *emitSetupComplete {
			fmt.Println("Emitting setup_complete")
			path := filepath.Join(output, "sdk.jsonl")
			message := []byte(`{"antithesis_setup": { "status": "complete", "details": "test-arranger" }}`)
			if err := os.WriteFile(path, message, 0666); err != nil {
				return err
			}
		}

		select {}
	}

	makeIter := randomCommand
	if *once {
		makeIter = slices.Values
	}

	return executeTests(suite, *maxDelay, makeIter)
}

// readTests reads all test commands from the given directory and classifies them.
func readTests(scriptsPath string) (*TestSuite, error) {
	suite := &TestSuite{}

	err := filepath.WalkDir(scriptsPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}

		// Check if executable
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&0111 == 0 {
			return nil // not executable
		}

		// Parse the command
		cmd, err := parseCommand(scriptsPath, path)
		if err != nil {
			// Collect executables that don't match any known pattern
			suite.Unknown = append(suite.Unknown, path)
			return nil
		}

		// Classify the command
		switch cmd.Type {
		case CommandTypeFirst:
			suite.First = append(suite.First, cmd)
		case CommandTypeParallelDriver, CommandTypeSerialDriver, CommandTypeSingletonDriver:
			suite.Drivers = append(suite.Drivers, cmd)
		case CommandTypeAnytime:
			suite.Anytime = append(suite.Anytime, cmd)
		case CommandTypeEventually:
			suite.Eventually = append(suite.Eventually, cmd)
		case CommandTypeFinally:
			suite.Finally = append(suite.Finally, cmd)
		}

		return nil
	})

	if err != nil {
		return nil, err
	}

	return suite, nil
}

// parseCommand parses a command path and extracts its type and name.
func parseCommand(basePath, fullPath string) (TestCommand, error) {
	relPath, err := filepath.Rel(basePath, fullPath)
	if err != nil {
		return TestCommand{}, err
	}

	parts := strings.SplitN(relPath, string(filepath.Separator), 2)
	if len(parts) != 2 {
		return TestCommand{}, errors.New("invalid path structure")
	}

	testName := parts[0]
	fileName := parts[1]

	// Parse the command type from the filename
	cmdType, cmdName, err := parseCommandType(fileName)
	if err != nil {
		return TestCommand{}, err
	}

	return TestCommand{
		Path:     fullPath,
		Type:     cmdType,
		TestName: testName,
		Name:     cmdName,
	}, nil
}

// parseCommandType extracts the command type and name from a filename.
func parseCommandType(fileName string) (CommandType, string, error) {
	prefixes := []struct {
		prefix  string
		cmdType CommandType
	}{
		{"first_", CommandTypeFirst},
		{"parallel_driver_", CommandTypeParallelDriver},
		{"serial_driver_", CommandTypeSerialDriver},
		{"singleton_driver_", CommandTypeSingletonDriver},
		{"anytime_", CommandTypeAnytime},
		{"eventually_", CommandTypeEventually},
		{"finally_", CommandTypeFinally},
	}

	for _, p := range prefixes {
		if name, ok := strings.CutPrefix(fileName, p.prefix); ok {
			return p.cmdType, name, nil
		}
	}

	return "", "", errors.New("unknown command type")
}

func randomCommand(cmds []TestCommand) iter.Seq[TestCommand] {
	return func(yield func(TestCommand) bool) {
		n := rand.Intn(len(cmds))
		if !yield(cmds[n]) {
			return
		}
	}
}

// executeTests runs the test suite according to the execution model.
func executeTests(suite *TestSuite, maxDelay time.Duration, makeIter func([]TestCommand) iter.Seq[TestCommand]) error {
	// Set up signal handling with context
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	runCommand := func(ctx context.Context, cmd TestCommand) <-chan struct{} {
		fmt.Printf("Running [%s] %s/%s\n", cmd.Type, cmd.TestName, cmd.Name)
		execCmd := exec.CommandContext(ctx, cmd.Path)
		execCmd.Stdout = os.Stdout
		execCmd.Stderr = os.Stderr
		done := make(chan struct{}, 1)
		go func() {
			err := execCmd.Run()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %s\n", err)
			}
			done <- struct{}{}
		}()
		return done
	}

	// We treat anytime like a driver for simplicities sake.
	drivers := append(suite.Drivers, suite.Anytime...)

	// Execute first commands
	for _, cmd := range suite.First {
		select {
		case <-runCommand(ctx, cmd):
			// Nothing to do
		case <-ctx.Done():
			goto finally
		}
	}

	// Execute commands in a loop until SIGINT.
	if len(drivers) == 0 {
		<-ctx.Done()
	} else {
		for cmd := range makeIter(drivers) {
			delay := time.Duration(rand.Int63n(int64(maxDelay)))

			select {
			case <-time.After(delay):
				// Nothing to do
			case <-ctx.Done():
				goto finally
			}

			select {
			case <-runCommand(ctx, cmd):
				// Nothing to do
			case <-ctx.Done():
				goto finally
			}
		}
	}

finally:
	// Deregister the handler so second SIGINT kills immediately
	stop()

	// Run finally scripts
	for _, cmd := range suite.Finally {
		<-runCommand(context.Background(), cmd)
	}

	return nil
}
