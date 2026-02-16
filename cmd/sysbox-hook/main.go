package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/nestybox/sysbox-fs/sysbox-ipc/sysboxFsGrpc/sysboxFsProtobuf"
)

// OCIState is the minimal structure to read the JSON that runc pipes to stdin.
type OCIState struct {
	Pid int `json:"pid"`
}

func main() {
	// 1. Read everything that NRI has passed to us.
	containerID := os.Getenv("CONTAINER_ID")
	hostname := os.Getenv("HOSTNAME")
	ctimeStr := os.Getenv("CTIME")

	if containerID == "" || ctimeStr == "" {
		fmt.Fprintf(os.Stderr, "Error: Missing environment variables\n")
		os.Exit(1)
	}

	ctimeNano, _ := strconv.ParseInt(ctimeStr, 10, 64)
	exactTime := time.Unix(0, ctimeNano)

	// 2. Read from Standard Input (runc is sending us the container state).
	var state OCIState
	if err := json.NewDecoder(os.Stdin).Decode(&state); err != nil {
		fmt.Fprintf(os.Stderr, "Error decoding OCI state: %v\n", err)
		os.Exit(1)
	}

	if state.Pid == 0 {
		fmt.Fprintf(os.Stderr, "Error: PID not found in OCI state\n")
		os.Exit(1)
	}

	// 3. Connect to sysbox-fs (The daemon waiting for the PID).
	socketPath := "unix:///run/sysbox/sysfs.sock"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	conn, err := grpc.DialContext(ctx, socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithBlock())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error connecting to sysbox-fs: %v\n", err)
		os.Exit(1) // If it fails, we stop the container from starting.
	}
	defer conn.Close()

	client := pb.NewSysboxStateChannelClient(conn)

	// 4. REGISTRATION (Sending the PID!).
	req := &pb.ContainerData{
		Id:       containerID,
		InitPid:  int32(state.Pid),
		Hostname: hostname,
		Netns:    fmt.Sprintf("/proc/%d/ns/net", state.Pid), // sysbox-fs needs this!
		Ctime:    timestamppb.New(exactTime),
		UidFirst: 0,
		UidSize:  65536,
		GidFirst: 0,
		GidSize:  65536,
	}

	_, err = client.ContainerRegistration(context.Background(), req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ContainerRegistration error: %v\n", err)
		os.Exit(1)
	}

	// If we get here without errors, the Hook exits with code 0.
	// Runc understands that everything is fine and starts the container!
	os.Exit(0)
}
