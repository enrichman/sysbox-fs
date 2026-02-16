package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/containerd/nri/pkg/api"
	"github.com/containerd/nri/pkg/stub"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/nestybox/sysbox-fs/sysbox-ipc/sysboxFsGrpc/sysboxFsProtobuf"
)

type MyNRIPlugin struct {
	stub stub.Stub
}

func (p *MyNRIPlugin) CreateContainer(ctx context.Context, pod *api.PodSandbox, container *api.Container) (*api.ContainerAdjustment, []*api.ContainerUpdate, error) {

	fmt.Printf("\n🚀 NRI EVENT: Container creation %s detected!\n", container.Id[:12])

	// --- 1. CONNECT TO SYSBOX-FS ---
	socketPath := "unix:///run/sysbox/sysfs.sock"
	dialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	conn, err := grpc.DialContext(dialCtx, socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithBlock())
	if err != nil {
		fmt.Printf("   ❌ gRPC connection error to sysbox-fs: %v\n", err)
		return nil, nil, nil // Let the container pass even if sysbox-fs is down
	}
	defer conn.Close()

	client := pb.NewSysboxStateChannelClient(conn)

	// --- 2. PHASE 1: PRE-REGISTRATION (Without PID) ---
	hostname := container.Name
	if pod != nil {
		hostname = pod.Name // If it's part of a Pod, we use the Pod's name
	}

	creationTime := time.Now()

	req := &pb.ContainerData{
		Id:       container.Id,
		Hostname: hostname,
		Ctime:    timestamppb.Now(),
		UidFirst: 0,
		UidSize:  65536,
		GidFirst: 0,
		GidSize:  65536,
		// NOTE: InitPid and Netns are NOT present. We will set them in Phase 2!
	}

	fmt.Println("   ⏳ Phase 1: Sending ContainerPreRegistration...")
	_, err = client.ContainerPreRegistration(ctx, req)
	if err != nil {
		fmt.Printf("   ❌ Pre-Registration Error: %v\n", err)
		return nil, nil, nil
	}
	fmt.Printf("   ✅ Pre-registration complete! Folders created for %s\n", container.Id[:12])

	// --- 3. ADJUSTMENT: PREPARE THE GROUND FOR RUNC AND SYSBOX-FS ---

	// A. Virtual Mounts: We tell containerd to overwrite /proc/uptime with the fake one
	sysboxPath := fmt.Sprintf("/var/lib/sysboxfs/%s/proc/uptime", container.Id)

	mounts := []*api.Mount{
		{
			Source:      sysboxPath,
			Destination: "/proc/uptime",
			Type:        "bind",                        // Using "bind" is correct
			Options:     []string{"rbind", "rprivate"}, // These options are typical for bind mounts
		},
	}

	// B. The Hook (Phase 2): We tell runc to launch our binary as soon as it creates the container
	// We use the api.Hooks struct and place the hook in the "CreateContainer" phase
	ociHooks := &api.Hooks{
		CreateContainer: []*api.Hook{
			{
				Path: "/opt/sysbox/bin/sysbox-hook",
				Args: []string{"sysbox-hook"},
				Env: []string{
					"CONTAINER_ID=" + container.Id,
					"HOSTNAME=" + hostname,
					fmt.Sprintf("CTIME=%d", creationTime.UnixNano()),
				},
			},
		},
	}

	adjust := &api.ContainerAdjustment{
		Mounts: mounts,
		Hooks:  ociHooks,
	}

	fmt.Println("   🛠️  Adjustment injected: 1 Mount and 1 Hook")
	fmt.Println("--------------------------------------------------")
	return adjust, nil, nil
}

func main() {
	plugin := &MyNRIPlugin{}

	opts := []stub.Option{
		stub.WithPluginName("it.enrichman.sysbox-nri"),
		stub.WithPluginIdx("00"),
	}

	s, err := stub.New(plugin, opts...)
	if err != nil {
		fmt.Printf("❌ Error creating NRI stub: %v\n", err)
		os.Exit(1)
	}
	plugin.stub = s

	fmt.Println("🎧 sysbox-nri plugin listening on /var/run/nri/nri.sock...")

	err = plugin.stub.Start(context.Background())
	if err != nil {
		fmt.Printf("❌ Error starting plugin: %v\n", err)
		os.Exit(1)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	fmt.Println("👋 Exiting...")
	plugin.stub.Stop()
}
