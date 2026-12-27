package main

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"strconv"
	"time"
)

const shellConnectTimeout = 12 * time.Second

type shellConnection struct {
	*net.TCPConn
	input *bufio.Reader
}

func (c *shellConnection) Write(p []byte) (int, error) {
	// A stalled Electron process must not stall launcher shutdown or focus.
	if err := c.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return 0, err
	}
	return c.TCPConn.Write(p)
}

// Electron's Windows GUI process can see EOF on the inherited stdio even
// while its launcher is alive. Supervise it via one authenticated loopback
// connection. The monitor, which is a Go executable, keeps its lifetime pipe.
func startWindowsShell(cmd *exec.Cmd, signals *shellOutput) (io.WriteCloser, <-chan error, error) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, nil, fmt.Errorf("open desktop control: %w", err)
	}
	defer listener.Close()
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, nil, errors.New("could not initialize desktop control")
	}
	token := hex.EncodeToString(secret[:])
	cmd.Env = append(cmd.Env,
		"PS_DESKTOP_CONTROL_PORT="+strconv.Itoa(listener.Addr().(*net.TCPAddr).Port),
		"PS_DESKTOP_CONTROL_TOKEN="+token)
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("start desktop shell: %w", err)
	}
	processDone := make(chan error, 1)
	go func() { processDone <- cmd.Wait() }()
	type connectionResult struct {
		conn *shellConnection
		err  error
	}
	connected := make(chan connectionResult, 1)
	go func() {
		conn, err := acceptShellConnection(listener, token, time.Now().Add(shellConnectTimeout))
		connected <- connectionResult{conn, err}
	}()

	var result connectionResult
	select {
	case err := <-processDone:
		_ = listener.Close()
		result = <-connected
		if result.conn != nil {
			_ = result.conn.Close()
		}
		return nil, nil, fmt.Errorf("desktop shell exited before connecting (status %v)", err)
	case result = <-connected:
		if result.err != nil {
			_ = cmd.Process.Kill()
			<-processDone
			return nil, nil, result.err
		}
	}
	log.Print("desktop_shell_control state=connected transport=loopback")
	finished := make(chan error, 1)
	go func() {
		_, inputErr := io.Copy(signals, result.conn.input)
		_ = result.conn.Close()
		select {
		case err := <-processDone:
			finished <- err
		case <-time.After(3 * time.Second):
			log.Print("desktop_shell_control state=stalled transport=loopback")
			_ = cmd.Process.Kill()
			<-processDone
			finished <- errors.New("desktop shell did not exit after closing its connection")
		}
		if inputErr != nil {
			log.Print("desktop_shell_control state=read-failed transport=loopback")
		}
	}()
	return result.conn, finished, nil
}

func acceptShellConnection(listener *net.TCPListener, token string, deadline time.Time) (*shellConnection, error) {
	if err := listener.SetDeadline(deadline); err != nil {
		return nil, errors.New("could not set the desktop control timeout")
	}
	for {
		conn, err := listener.AcceptTCP()
		if err != nil {
			return nil, errors.New("desktop shell control did not connect")
		}
		now := time.Now()
		_ = conn.SetReadDeadline(now.Add(min(deadline.Sub(now), time.Second)))
		input := bufio.NewReaderSize(conn, 128)
		line, err := input.ReadSlice('\n')
		if err == nil && subtle.ConstantTimeCompare(line, []byte(token+"\n")) == 1 {
			_ = conn.SetReadDeadline(time.Time{})
			return &shellConnection{conn, input}, nil
		}
		log.Print("desktop_shell_control state=rejected transport=loopback")
		_ = conn.Close()
	}
}
