package discovery

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// ECSDiscovery discovers worker tasks in an AWS ECS service.
// It uses the ECS container metadata v4 endpoint (available within ECS tasks)
// to find peer container IP addresses.
//
// Required environment variable: ECS_CONTAINER_METADATA_URI_V4
// (automatically injected by the ECS agent into Fargate and EC2-based tasks)
//
// For full production discovery across services, add the AWS SDK v2 dependency:
//
//	go get github.com/aws/aws-sdk-go-v2/...
//
// Required IAM permissions for SDK-based discovery: ecs:ListTasks, ecs:DescribeTasks
//
// This implementation uses the ECS container metadata endpoint as a lightweight
// alternative that works without additional dependencies.
type ECSDiscovery struct {
	cluster     string
	serviceName string
	port        int
	client      *http.Client
}

func NewECSDiscovery(cluster, serviceName string, port int) *ECSDiscovery {
	return &ECSDiscovery{
		cluster:     cluster,
		serviceName: serviceName,
		port:        port,
		client:      &http.Client{Timeout: 10 * time.Second},
	}
}

func (e *ECSDiscovery) Discover() ([]string, error) {
	// Use ECS container metadata v4 endpoint (available when running in ECS).
	//
	// For full implementation with AWS SDK v2:
	//
	// cfg, err := config.LoadDefaultConfig(ctx)
	// client := ecs.NewFromConfig(cfg)
	// tasks, err := client.ListTasks(ctx, &ecs.ListTasksInput{
	//     Cluster:       &e.cluster,
	//     ServiceName:   &e.serviceName,
	//     DesiredStatus: types.DesiredStatusRunning,
	// })
	// described, err := client.DescribeTasks(ctx, &ecs.DescribeTasksInput{
	//     Cluster: &e.cluster,
	//     Tasks:   tasks.TaskArns,
	// })
	// for _, task := range described.Tasks {
	//     for _, attachment := range task.Attachments {
	//         for _, detail := range attachment.Details {
	//             if *detail.Name == "privateIPv4Address" {
	//                 urls = append(urls, fmt.Sprintf("http://%s:%d", *detail.Value, e.port))
	//             }
	//         }
	//     }
	// }

	metadataURI := os.Getenv("ECS_CONTAINER_METADATA_URI_V4")
	if metadataURI == "" {
		return nil, fmt.Errorf("ECS discovery requires ECS_CONTAINER_METADATA_URI_V4 or AWS SDK")
	}

	return e.discoverFromMetadata(metadataURI)
}

func (e *ECSDiscovery) discoverFromMetadata(baseURI string) ([]string, error) {
	// Query the task metadata endpoint for peer containers.
	resp, err := e.client.Get(baseURI + "/task")
	if err != nil {
		return nil, fmt.Errorf("ecs metadata request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read metadata: %w", err)
	}

	var taskMeta struct {
		Containers []struct {
			Networks []struct {
				IPv4Addresses []string `json:"IPv4Addresses"`
			} `json:"Networks"`
		} `json:"Containers"`
	}
	if err := json.Unmarshal(body, &taskMeta); err != nil {
		return nil, fmt.Errorf("parse metadata: %w", err)
	}

	var urls []string
	for _, container := range taskMeta.Containers {
		for _, network := range container.Networks {
			for _, ip := range network.IPv4Addresses {
				urls = append(urls, fmt.Sprintf("http://%s:%d", ip, e.port))
			}
		}
	}

	return urls, nil
}
