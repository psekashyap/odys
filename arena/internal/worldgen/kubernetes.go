package worldgen

import (
	"bytes"
	"fmt"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/intervention"
)

const (
	kubernetesNamespacePlaceholder = "__ARENA_NAMESPACE__"

	logicalArenaNodeImage     = "__ARENA_NODE_IMAGE__"
	logicalTrafficImage       = "__ARENA_TRAFFIC_IMAGE__"
	logicalRedisImage         = "__ARENA_REDIS_IMAGE__"
	logicalPostgresImage      = "__ARENA_POSTGRES_IMAGE__"
	logicalRabbitMQImage      = "__ARENA_RABBITMQ_IMAGE__"
	logicalRabbitMQCPU        = "__ARENA_RABBITMQ_CPU__"
	logicalRabbitMQMemory     = "__ARENA_RABBITMQ_MEMORY__"
	logicalKafkaImage         = "__ARENA_KAFKA_IMAGE__"
	logicalKafkaCPU           = "__ARENA_KAFKA_CPU__"
	logicalKafkaMemory        = "__ARENA_KAFKA_MEMORY__"
	logicalMinIOImage         = "__ARENA_MINIO_IMAGE__"
	logicalMinIOCPU           = "__ARENA_MINIO_CPU__"
	logicalMinIOMemory        = "__ARENA_MINIO_MEMORY__"
	logicalOTelCollectorImage = "__ARENA_OTEL_COLLECTOR_IMAGE__"
)

type kubernetesEnv struct {
	Name       string
	Value      string
	SecretName string
	SecretKey  string
}

func addKubernetesTemplates(
	files map[string][]byte,
	world WorldSpec,
	traceSink bool,
) error {
	if files == nil {
		return fmt.Errorf(
			"deterministic bundle files are required",
		)
	}

	asyncRuntime, err :=
		resolveAsyncTransportRuntime(world)
	if err != nil {
		return fmt.Errorf(
			"resolve async transport runtime: %w",
			err,
		)
	}

	configPaths := make(
		[]string,
		0,
	)

	for path := range files {
		if strings.HasPrefix(
			path,
			"configs/",
		) &&
			strings.HasSuffix(
				path,
				".yaml",
			) {
			configPaths = append(
				configPaths,
				path,
			)
		}
	}

	sort.Strings(configPaths)

	if len(configPaths) == 0 {
		return fmt.Errorf(
			"no generated service configs found",
		)
	}

	files["manifests/namespace.yaml"] = []byte(
		renderNamespaceManifest(),
	)

	for _, configPath := range configPaths {
		raw := files[configPath]

		cfg, err := config.Load(
			bytes.NewReader(raw),
		)
		if err != nil {
			return fmt.Errorf(
				"load generated config %s for Kubernetes templates: %w",
				configPath,
				err,
			)
		}

		serviceName := cfg.Service.Name
		base := fmt.Sprintf(
			"manifests/services/%s",
			serviceName,
		)

		files[base+"/configmap.yaml"] = []byte(
			renderServiceConfigMap(
				serviceName,
				raw,
			),
		)

		deployment := renderServiceDeploymentForAsyncRuntime(
			serviceName,
			cfg,
			asyncRuntime,
		)
		if n := world.Overrides.ReplicasFor(serviceName); n != 1 {
			// A V2 replica override (overrides.go), already bounded by
			// WorldOverrides.Validate: exactly the one spec.replicas line.
			const one = "\nspec:\n  replicas: 1\n"
			if strings.Count(deployment, one) != 1 {
				return fmt.Errorf("render %s: replicas override found %d spec.replicas lines", serviceName, strings.Count(deployment, one))
			}
			deployment = strings.Replace(deployment, one, fmt.Sprintf("\nspec:\n  replicas: %d\n", n), 1)
		}
		files[base+"/deployment.yaml"] = []byte(deployment)

		files[base+"/service.yaml"] = []byte(
			renderServiceService(
				serviceName,
				cfg.Server.Port,
			),
		)
	}

	resources := append(
		[]DatastoreResourceSpec(nil),
		world.Datastores...,
	)

	sort.Slice(
		resources,
		func(i, j int) bool {
			return resources[i].Name < resources[j].Name
		},
	)

	for _, resource := range resources {
		base := "manifests/infra/" + resource.Name

		switch resource.Kind {
		case "postgres":
			files[base+"-deployment.yaml"] = []byte(
				renderPostgresDeployment(
					resource.Name,
					resource.Capacity,
				),
			)
			files[base+"-service.yaml"] = []byte(
				renderPostgresService(resource.Name),
			)

		case "redis":
			files[base+"-deployment.yaml"] = []byte(
				renderRedisDeployment(
					resource.Name,
					resource.Capacity,
				),
			)
			files[base+"-service.yaml"] = []byte(
				renderRedisService(resource.Name),
			)

		case "minio":
			files[base+"-deployment.yaml"] = []byte(
				renderMinIODeployment(
					resource.Name,
				),
			)
			files[base+"-service.yaml"] = []byte(
				renderMinIOService(
					resource.Name,
				),
			)

		default:
			return fmt.Errorf(
				"unsupported datastore resource %q kind %q",
				resource.Name,
				resource.Kind,
			)
		}
	}

	if asyncRuntime.Provider == "rabbitmq" {
		base := "manifests/infra/" +
			asyncRuntime.ResourceName

		files[base+"-deployment.yaml"] =
			[]byte(
				renderRabbitMQDeployment(
					asyncRuntime.ResourceName,
				),
			)

		files[base+"-service.yaml"] =
			[]byte(
				renderRabbitMQService(
					asyncRuntime.ResourceName,
				),
			)
	}

	if asyncRuntime.Provider == "kafka" {
		base := "manifests/infra/" +
			asyncRuntime.ResourceName

		files[base+"-deployment.yaml"] =
			[]byte(
				renderKafkaDeployment(
					asyncRuntime.ResourceName,
				),
			)

		files[base+"-service.yaml"] =
			[]byte(
				renderKafkaService(
					asyncRuntime.ResourceName,
				),
			)
	}

	files["manifests/infra/otel-configmap.yaml"] = []byte(
		renderOTelConfigMap(traceSink),
	)

	files["manifests/infra/otel-deployment.yaml"] = []byte(
		renderOTelDeployment(),
	)

	files["manifests/infra/otel-service.yaml"] = []byte(
		renderOTelService(),
	)

	if traceSink {
		contract, err := TraceSinkContractForWorld(world)
		if err != nil {
			return fmt.Errorf("trace sink contract: %w", err)
		}

		files["manifests/infra/trace-sink-deployment.yaml"] = []byte(
			renderTraceSinkDeployment(contract),
		)

		files["manifests/infra/trace-sink-service.yaml"] = []byte(
			renderTraceSinkService(),
		)
	}

	trafficRaw, ok := files["traffic.json"]
	if !ok || len(trafficRaw) == 0 {
		return fmt.Errorf(
			"deterministic traffic.json is required",
		)
	}

	files["manifests/traffic/configmap.yaml"] = []byte(
		renderTrafficConfigMap(
			trafficRaw,
		),
	)

	files["manifests/traffic/deployment.yaml"] = []byte(
		renderTrafficDeployment(),
	)

	return nil
}

type asyncTransportRuntime struct {
	Provider     string
	ResourceName string
	Legacy       bool
}

func resolveAsyncTransportRuntime(
	world WorldSpec,
) (asyncTransportRuntime, error) {
	if len(world.Queues) == 0 {
		if world.AsyncTransport != nil {
			return asyncTransportRuntime{}, fmt.Errorf(
				"async transport realization exists without logical queues",
			)
		}

		return asyncTransportRuntime{}, nil
	}

	// Historical Day4A worlds remain Redis Streams worlds.
	if world.AsyncTransport == nil {
		backing, err := queueBackingResource(world)
		if err != nil {
			return asyncTransportRuntime{}, err
		}

		return asyncTransportRuntime{
			Provider:     "redis_streams",
			ResourceName: backing,
			Legacy:       true,
		}, nil
	}

	realization := world.AsyncTransport

	if realization.ResourceName == "" {
		return asyncTransportRuntime{}, fmt.Errorf(
			"async transport resource_name is required",
		)
	}

	logicalQueues := make(
		[]string,
		0,
		len(world.Queues),
	)

	seenLogical := make(
		map[string]struct{},
		len(world.Queues),
	)

	for _, queue := range world.Queues {
		if queue.Name == "" {
			return asyncTransportRuntime{}, fmt.Errorf(
				"logical queue has empty name",
			)
		}

		if _, duplicate :=
			seenLogical[queue.Name]; duplicate {
			return asyncTransportRuntime{}, fmt.Errorf(
				"duplicate logical queue %q",
				queue.Name,
			)
		}

		seenLogical[queue.Name] =
			struct{}{}

		logicalQueues = append(
			logicalQueues,
			queue.Name,
		)
	}

	sort.Strings(logicalQueues)

	realizedQueues := append(
		[]string(nil),
		realization.Queues...,
	)

	sort.Strings(realizedQueues)

	if len(realizedQueues) !=
		len(logicalQueues) {
		return asyncTransportRuntime{}, fmt.Errorf(
			"async realization queues=%d logical queues=%d",
			len(realizedQueues),
			len(logicalQueues),
		)
	}

	for i := range logicalQueues {
		if i > 0 &&
			realizedQueues[i] ==
				realizedQueues[i-1] {
			return asyncTransportRuntime{}, fmt.Errorf(
				"async realization contains duplicate queue %q",
				realizedQueues[i],
			)
		}

		if realizedQueues[i] !=
			logicalQueues[i] {
			return asyncTransportRuntime{}, fmt.Errorf(
				"async realization queue[%d]=%q want=%q",
				i,
				realizedQueues[i],
				logicalQueues[i],
			)
		}
	}

	switch realization.Provider {
	case "redis_streams":
		if realization.RabbitMQCapacity != nil {
			return asyncTransportRuntime{}, fmt.Errorf(
				"redis_streams realization must not carry RabbitMQ capacity",
			)
		}

		if realization.KafkaCapacity != nil {
			return asyncTransportRuntime{}, fmt.Errorf(
				"redis_streams realization must not carry Kafka capacity",
			)
		}

		backing, err := queueBackingResource(world)
		if err != nil {
			return asyncTransportRuntime{}, err
		}

		if realization.ResourceName != backing {
			return asyncTransportRuntime{}, fmt.Errorf(
				"redis_streams resource=%q want=%q",
				realization.ResourceName,
				backing,
			)
		}

	case "rabbitmq":
		if realization.RabbitMQCapacity == nil {
			return asyncTransportRuntime{}, fmt.Errorf(
				"rabbitmq realization requires capacity",
			)
		}

		if realization.KafkaCapacity != nil {
			return asyncTransportRuntime{}, fmt.Errorf(
				"rabbitmq realization must not carry Kafka capacity",
			)
		}

		capacity :=
			realization.RabbitMQCapacity

		if capacity.MaxConnections <= 0 ||
			capacity.MaxChannels <= 0 ||
			capacity.MaxConcurrency <= 0 {
			return asyncTransportRuntime{}, fmt.Errorf(
				"rabbitmq realization capacity must be positive",
			)
		}

		if capacity.Headroom < 0 ||
			capacity.Headroom >= 1 {
			return asyncTransportRuntime{}, fmt.Errorf(
				"rabbitmq realization headroom must be >= 0 and < 1",
			)
		}

		for _, datastore := range world.Datastores {
			if datastore.Name ==
				realization.ResourceName {
				return asyncTransportRuntime{}, fmt.Errorf(
					"rabbitmq resource %q collides with datastore",
					realization.ResourceName,
				)
			}
		}

	case "kafka":
		if realization.RabbitMQCapacity != nil {
			return asyncTransportRuntime{}, fmt.Errorf(
				"kafka realization must not carry RabbitMQ capacity",
			)
		}

		if realization.KafkaCapacity == nil {
			return asyncTransportRuntime{}, fmt.Errorf(
				"kafka realization requires capacity",
			)
		}

		capacity :=
			realization.KafkaCapacity

		if capacity.MaxClients <= 0 ||
			capacity.MaxConsumerGroups <= 0 ||
			capacity.MaxPartitions <= 0 ||
			capacity.MaxConsumerConcurrency <= 0 {
			return asyncTransportRuntime{}, fmt.Errorf(
				"kafka realization capacity must be positive",
			)
		}

		if capacity.Headroom < 0 ||
			capacity.Headroom >= 1 {
			return asyncTransportRuntime{}, fmt.Errorf(
				"kafka realization headroom must be >= 0 and < 1",
			)
		}

		for _, datastore := range world.Datastores {
			if datastore.Name ==
				realization.ResourceName {
				return asyncTransportRuntime{}, fmt.Errorf(
					"kafka resource %q collides with datastore",
					realization.ResourceName,
				)
			}
		}

	default:
		return asyncTransportRuntime{}, fmt.Errorf(
			"unsupported async transport provider %q",
			realization.Provider,
		)
	}

	return asyncTransportRuntime{
		Provider:     realization.Provider,
		ResourceName: realization.ResourceName,
	}, nil
}

func queueBackingResource(
	world WorldSpec,
) (string, error) {
	if len(world.Queues) == 0 {
		return "", nil
	}

	resourceByName := make(
		map[string]DatastoreResourceSpec,
		len(world.Datastores),
	)

	for _, resource := range world.Datastores {
		resourceByName[resource.Name] = resource
	}

	backing := world.Queues[0].BackingResource
	if backing == "" {
		return "", fmt.Errorf(
			"queue %q has empty backing resource",
			world.Queues[0].Name,
		)
	}

	resource, ok := resourceByName[backing]
	if !ok {
		return "", fmt.Errorf(
			"queue backing resource %q does not exist",
			backing,
		)
	}

	if resource.Kind != "redis" {
		return "", fmt.Errorf(
			"queue backing resource %q kind=%q want redis",
			backing,
			resource.Kind,
		)
	}

	for _, queue := range world.Queues {
		if queue.BackingResource != backing {
			return "", fmt.Errorf(
				"queue %q backing=%q differs from shared Day4A backing %q",
				queue.Name,
				queue.BackingResource,
				backing,
			)
		}
	}

	return backing, nil
}

func renderNamespaceManifest() string {
	return fmt.Sprintf(
		`apiVersion: v1
kind: Namespace
metadata:
  name: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/managed-by: arena-ctl
`,
		kubernetesNamespacePlaceholder,
	)
}

func renderServiceConfigMap(
	service string,
	raw []byte,
) string {
	indicator, body := yamlLiteral(
		raw,
		"    ",
	)

	return fmt.Sprintf(
		`apiVersion: v1
kind: ConfigMap
metadata:
  name: %s-config
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: arena-ctl
data:
  config.yaml: %s
%s`,
		service,
		kubernetesNamespacePlaceholder,
		service,
		indicator,
		body,
	)
}

func renderServiceDeployment(
	service string,
	cfg config.Config,
	queueBacking string,
) string {
	return renderServiceDeploymentForAsyncRuntime(
		service,
		cfg,
		asyncTransportRuntime{
			Provider:     "redis_streams",
			ResourceName: queueBacking,
			Legacy:       true,
		},
	)
}

func renderServiceDeploymentForAsyncRuntime(
	service string,
	cfg config.Config,
	asyncRuntime asyncTransportRuntime,
) string {
	env := serviceEnvironmentForAsyncRuntime(
		cfg,
		asyncRuntime,
	)

	var envBlock strings.Builder

	if len(env) > 0 {
		envBlock.WriteString("        env:\n")

		for _, item := range env {
			if item.SecretName != "" {
				fmt.Fprintf(
					&envBlock,
					"        - name: %s\n"+
						"          valueFrom:\n"+
						"            secretKeyRef:\n"+
						"              name: %s\n"+
						"              key: %s\n",
					item.Name,
					item.SecretName,
					item.SecretKey,
				)
				continue
			}

			fmt.Fprintf(
				&envBlock,
				"        - name: %s\n          value: %q\n",
				item.Name,
				item.Value,
			)
		}
	}

	return fmt.Sprintf(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: %s
  template:
    metadata:
      labels:
        arena.aiops/owned: "true"
        app.kubernetes.io/name: %s
        app.kubernetes.io/managed-by: arena-ctl
    spec:
      automountServiceAccountToken: false
      containers:
      - name: arena-node
        image: %s
        resources:
          requests:
            cpu: "__ARENA_NODE_CPU__"
            memory: "__ARENA_NODE_MEMORY__"
        imagePullPolicy: IfNotPresent
        args:
        - -config
        - /etc/arena/config.yaml
%s        ports:
        - name: http
          containerPort: %d
        startupProbe:
          httpGet:
            path: /health
            port: http
          periodSeconds: 2
          timeoutSeconds: 1
          failureThreshold: 15
        readinessProbe:
          httpGet:
            path: /ready
            port: http
          initialDelaySeconds: 1
          periodSeconds: 2
        livenessProbe:
          httpGet:
            path: /health
            port: http
          initialDelaySeconds: 2
          periodSeconds: 5
        securityContext:
          allowPrivilegeEscalation: false
          readOnlyRootFilesystem: true
          runAsNonRoot: true
          capabilities:
            drop:
            - ALL
        volumeMounts:
        - name: arena-config
          mountPath: /etc/arena
          readOnly: true
      volumes:
      - name: arena-config
        configMap:
          name: %s-config
`,
		service,
		kubernetesNamespacePlaceholder,
		service,
		service,
		service,
		logicalArenaNodeImage,
		envBlock.String(),
		cfg.Server.Port,
		service,
	)
}

func renderServiceService(
	service string,
	port int,
) string {
	return fmt.Sprintf(
		`apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  selector:
    app.kubernetes.io/name: %s
  ports:
  - name: http
    port: %d
    targetPort: http
`,
		service,
		kubernetesNamespacePlaceholder,
		service,
		service,
		port,
	)
}

func renderRedisDeployment(
	resource string,
	capacity ProviderCapacitySpec,
) string {
	return fmt.Sprintf(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: %[1]s
  template:
    metadata:
      labels:
        arena.aiops/owned: "true"
        app.kubernetes.io/name: %[1]s
        app.kubernetes.io/managed-by: arena-ctl
    spec:
      automountServiceAccountToken: false
      containers:
      - name: redis
        image: %[3]s
        resources:
          requests:
            cpu: "__ARENA_REDIS_CPU__"
            memory: "__ARENA_REDIS_MEMORY__"
        imagePullPolicy: IfNotPresent
        args:
        - "--maxclients"
        - "%[4]d"
        ports:
        - name: redis
          containerPort: 6379
`,
		resource,
		kubernetesNamespacePlaceholder,
		logicalRedisImage,
		capacity.MaxClients,
	)
}

func renderRedisService(resource string) string {
	return fmt.Sprintf(
		`apiVersion: v1
kind: Service
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  selector:
    app.kubernetes.io/name: %[1]s
  ports:
  - name: redis
    port: 6379
    targetPort: redis
`,
		resource,
		kubernetesNamespacePlaceholder,
	)
}

func renderMinIODeployment(
	resource string,
) string {
	return fmt.Sprintf(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: %[1]s
  template:
    metadata:
      labels:
        arena.aiops/owned: "true"
        app.kubernetes.io/name: %[1]s
        app.kubernetes.io/managed-by: arena-ctl
    spec:
      automountServiceAccountToken: false
      securityContext:
        fsGroup: 1000
      containers:
      - name: minio
        image: %[3]s
        imagePullPolicy: IfNotPresent
        resources:
          requests:
            cpu: %[4]q
            memory: %[5]q
        args:
        - server
        - /data
        env:
        - name: MINIO_ROOT_USER
          valueFrom:
            secretKeyRef:
              name: %[1]s-credentials
              key: access-key
        - name: MINIO_ROOT_PASSWORD
          valueFrom:
            secretKeyRef:
              name: %[1]s-credentials
              key: secret-key
        ports:
        - name: api
          containerPort: 9000
        startupProbe:
          httpGet:
            path: /minio/health/live
            port: api
          periodSeconds: 2
          timeoutSeconds: 1
          failureThreshold: 30
        readinessProbe:
          httpGet:
            path: /minio/health/ready
            port: api
          periodSeconds: 2
          timeoutSeconds: 1
          failureThreshold: 3
        livenessProbe:
          httpGet:
            path: /minio/health/live
            port: api
          initialDelaySeconds: 5
          periodSeconds: 10
          timeoutSeconds: 1
        securityContext:
          allowPrivilegeEscalation: false
          runAsNonRoot: true
          runAsUser: 1000
          runAsGroup: 1000
          capabilities:
            drop:
            - ALL
        volumeMounts:
        - name: minio-data
          mountPath: /data
      volumes:
      - name: minio-data
        emptyDir: {}
`,
		resource,
		kubernetesNamespacePlaceholder,
		logicalMinIOImage,
		logicalMinIOCPU,
		logicalMinIOMemory,
	)
}

func renderMinIOService(
	resource string,
) string {
	return fmt.Sprintf(
		`apiVersion: v1
kind: Service
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  selector:
    app.kubernetes.io/name: %[1]s
  ports:
  - name: api
    port: 9000
    targetPort: api
`,
		resource,
		kubernetesNamespacePlaceholder,
	)
}

func renderRabbitMQDeployment(
	resource string,
) string {
	return fmt.Sprintf(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: %[1]s
  template:
    metadata:
      labels:
        arena.aiops/owned: "true"
        app.kubernetes.io/name: %[1]s
        app.kubernetes.io/managed-by: arena-ctl
    spec:
      automountServiceAccountToken: false
      securityContext:
        fsGroup: 101
      containers:
      - name: rabbitmq
        image: %[3]s
        imagePullPolicy: IfNotPresent
        resources:
          requests:
            cpu: %[4]q
            memory: %[5]q
        env:
        - name: RABBITMQ_DEFAULT_USER
          value: "arena"
        - name: RABBITMQ_DEFAULT_PASS
          value: "arena"
        ports:
        - name: amqp
          containerPort: 5672
        startupProbe:
          exec:
            command:
            - rabbitmq-diagnostics
            - -q
            - ping
          periodSeconds: 2
          timeoutSeconds: 2
          failureThreshold: 30
        readinessProbe:
          exec:
            command:
            - rabbitmq-diagnostics
            - -q
            - ping
          periodSeconds: 2
          timeoutSeconds: 2
          failureThreshold: 3
        securityContext:
          allowPrivilegeEscalation: false
          runAsNonRoot: true
          runAsUser: 100
          runAsGroup: 101
          capabilities:
            drop:
            - ALL
        volumeMounts:
        - name: rabbitmq-data
          mountPath: /var/lib/rabbitmq
      volumes:
      - name: rabbitmq-data
        emptyDir: {}
`,
		resource,
		kubernetesNamespacePlaceholder,
		logicalRabbitMQImage,
		logicalRabbitMQCPU,
		logicalRabbitMQMemory,
	)
}

func renderRabbitMQService(
	resource string,
) string {
	return fmt.Sprintf(
		`apiVersion: v1
kind: Service
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  selector:
    app.kubernetes.io/name: %[1]s
  ports:
  - name: amqp
    port: 5672
    targetPort: amqp
`,
		resource,
		kubernetesNamespacePlaceholder,
	)
}

func renderKafkaDeployment(
	resource string,
) string {
	return fmt.Sprintf(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: %[1]s
  template:
    metadata:
      labels:
        arena.aiops/owned: "true"
        app.kubernetes.io/name: %[1]s
        app.kubernetes.io/managed-by: arena-ctl
    spec:
      automountServiceAccountToken: false
      securityContext:
        fsGroup: 1000
      initContainers:
      - name: kafka-config
        image: %[3]s
        imagePullPolicy: IfNotPresent
        command:
        - /bin/bash
        - -lc
        args:
        - |
          cp /etc/kafka/docker/server.properties /mnt/shared/config/server.properties
          grep -qx 'advertised.listeners=PLAINTEXT://localhost:9092' /mnt/shared/config/server.properties
          sed -i 's|^advertised.listeners=PLAINTEXT://localhost:9092$|advertised.listeners=PLAINTEXT://%[1]s:9092|' /mnt/shared/config/server.properties
          grep -qx 'listeners=PLAINTEXT://:9092,CONTROLLER://:9093' /mnt/shared/config/server.properties
          grep -qx 'controller.listener.names=CONTROLLER' /mnt/shared/config/server.properties
        securityContext:
          allowPrivilegeEscalation: false
          runAsNonRoot: true
          runAsUser: 1000
          runAsGroup: 1000
          capabilities:
            drop:
            - ALL
        volumeMounts:
        - name: kafka-config
          mountPath: /mnt/shared/config
      containers:
      - name: kafka
        image: %[3]s
        imagePullPolicy: IfNotPresent
        resources:
          requests:
            cpu: %[4]q
            memory: %[5]q
        ports:
        - name: kafka
          containerPort: 9092
        - name: controller
          containerPort: 9093
        startupProbe:
          exec:
            command:
            - /opt/kafka/bin/kafka-broker-api-versions.sh
            - --bootstrap-server
            - localhost:9092
          periodSeconds: 2
          timeoutSeconds: 5
          failureThreshold: 45
        readinessProbe:
          exec:
            command:
            - /opt/kafka/bin/kafka-broker-api-versions.sh
            - --bootstrap-server
            - localhost:9092
          periodSeconds: 2
          timeoutSeconds: 5
          failureThreshold: 3
        securityContext:
          allowPrivilegeEscalation: false
          runAsNonRoot: true
          runAsUser: 1000
          runAsGroup: 1000
          capabilities:
            drop:
            - ALL
        volumeMounts:
        - name: kafka-config
          mountPath: /mnt/shared/config
        - name: kafka-data
          mountPath: /var/lib/kafka/data
      volumes:
      - name: kafka-config
        emptyDir: {}
      - name: kafka-data
        emptyDir: {}
`,
		resource,
		kubernetesNamespacePlaceholder,
		logicalKafkaImage,
		logicalKafkaCPU,
		logicalKafkaMemory,
	)
}

func renderKafkaService(
	resource string,
) string {
	return fmt.Sprintf(
		`apiVersion: v1
kind: Service
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  selector:
    app.kubernetes.io/name: %[1]s
  ports:
  - name: kafka
    port: 9092
    targetPort: kafka
`,
		resource,
		kubernetesNamespacePlaceholder,
	)
}

func renderPostgresDeployment(
	resource string,
	capacity ProviderCapacitySpec,
) string {
	return fmt.Sprintf(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: %[1]s
  template:
    metadata:
      labels:
        arena.aiops/owned: "true"
        app.kubernetes.io/name: %[1]s
        app.kubernetes.io/managed-by: arena-ctl
    spec:
      automountServiceAccountToken: false
      containers:
      - name: postgres
        image: %[3]s
        resources:
          requests:
            cpu: "__ARENA_POSTGRES_CPU__"
            memory: "__ARENA_POSTGRES_MEMORY__"
        imagePullPolicy: IfNotPresent
        args:
        - "-c"
        - "max_connections=%[4]d"
        env:
        - name: POSTGRES_USER
          value: "arena"
        - name: POSTGRES_PASSWORD
          value: "arena"
        - name: POSTGRES_DB
          value: "arena"
        ports:
        - name: postgres
          containerPort: 5432
`,
		resource,
		kubernetesNamespacePlaceholder,
		logicalPostgresImage,
		capacity.MaxConnections,
	)
}

func renderPostgresService(resource string) string {
	return fmt.Sprintf(
		`apiVersion: v1
kind: Service
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %[1]s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  selector:
    app.kubernetes.io/name: %[1]s
  ports:
  - name: postgres
    port: 5432
    targetPort: postgres
`,
		resource,
		kubernetesNamespacePlaceholder,
	)
}

// TraceSinkName is the workload, Service and container name of the
// episode-scoped trace sink, and TraceSinkQueryPort is the port its HTTP
// readback listens on.
const (
	TraceSinkName      = "arena-trace-sink"
	TraceSinkOTLPPort  = 4317
	TraceSinkQueryPort = 4318
)

// The trace sink's explicit retention and memory contract (LD-001) is
// derived per world (TraceSinkContractForWorld, D6-TR-01). The sink keeps
// the most recently ingested spans up to a span bound and an estimated byte
// bound, and refuses to start unless those bounds cover the world's
// required evidence and the memory model fits under GOMEMLIMIT, which fits
// under the container memory limit. Memory request equals limit so the
// scheduler reserves what the sink may use, and cluster capacity counts it.
//
// The bounds are sized from the world's modelled span rate so that its
// whole observation window is still retained when it is read back after
// the settle; a window the sink nevertheless did not fully hold is still
// assessed INCOMPLETE (tracesink.Assess). The fixed 400k-span / 320 MiB
// contract held ~11 minutes at the ~460 spans/s of an 81-service 1-RPS
// world, less than the 12-minute window, and is now only the floor.
//
// The memory model reserves retained data, preallocated span slots, one
// bounded readback response, bounded in-flight ingest and the runtime base
// (tracesink.RequiredMemoryBytes); GOMEMLIMIT keeps 64 MiB soft headroom
// above it and the container limit 64 MiB above GOMEMLIMIT. The previous
// 640/576 MiB contract was OOM-killed live and is refused.

// TraceSinkExporterConsumers bounds the collector's concurrent exports to
// the sink. It equals tracesink.MaxConcurrentExports (checked by the
// liveworld contract test), so a healthy collector never exceeds the
// sink's admission and backpressure is reserved for genuine overload.
const TraceSinkExporterConsumers = 2

// traceSinkExporter is the collector's second traces exporter. It is an
// ordinary core-distribution `otlp` exporter pointed at the in-namespace
// sink Service; the existing `debug` exporter is retained unchanged, so the
// DAY4_FINAL collector behaviour is a strict subset of this one.
//
// sending_queue bounds concurrent exports to TraceSinkExporterConsumers and
// retry_on_failure retries the sink's explicit ResourceExhausted (with
// RetryInfo) backpressure instead of dropping (D6-RC-05).
var traceSinkExporter = fmt.Sprintf(`      otlp/arena-trace-sink:
        endpoint: arena-trace-sink:4317
        tls:
          insecure: true
        sending_queue:
          enabled: true
          num_consumers: %d
        retry_on_failure:
          enabled: true
`, TraceSinkExporterConsumers)

func renderOTelConfigMap(traceSink bool) string {
	exporters := ""
	pipelineExporters := ""

	if traceSink {
		exporters = traceSinkExporter
		pipelineExporters = "          - otlp/arena-trace-sink\n"
	}

	return fmt.Sprintf(
		`apiVersion: v1
kind: ConfigMap
metadata:
  name: otel-collector-config
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: otel-collector
    app.kubernetes.io/managed-by: arena-ctl
data:
  config.yaml: |
    receivers:
      otlp:
        protocols:
          grpc:
            endpoint: 0.0.0.0:4317
    exporters:
      debug:
        verbosity: detailed
%s    service:
      pipelines:
        traces:
          receivers:
          - otlp
          exporters:
          - debug
%s`,
		kubernetesNamespacePlaceholder,
		exporters,
		pipelineExporters,
	)
}

// renderTraceSinkDeployment deploys the sink from the same immutable Arena
// runtime image as arena-node and arena-traffic, with arena-node's CPU
// request, so no second image, digest, profile field or B1 preparation path
// exists. Its memory and retention are the explicit contract above, never a
// binary default. It mounts nothing, reads no Secret or ConfigMap, and its
// service account token is not mounted; the memory limit reaches it through
// the Downward API.
func renderTraceSinkDeployment(contract TraceSinkContract) string {
	return fmt.Sprintf(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: %s
  template:
    metadata:
      labels:
        arena.aiops/owned: "true"
        app.kubernetes.io/name: %s
        app.kubernetes.io/managed-by: arena-ctl
    spec:
      automountServiceAccountToken: false
      containers:
      - name: %s
        image: %s
        command:
        - /arena-trace-sink
        env:
        - name: ARENA_TRACE_SINK_MAX_SPANS
          value: "%d"
        - name: ARENA_TRACE_SINK_MAX_BYTES
          value: "%d"
        - name: ARENA_TRACE_SINK_REQUIRED_SPANS
          value: "%d"
        - name: ARENA_TRACE_SINK_REQUIRED_BYTES
          value: "%d"
        - name: GOMEMLIMIT
          value: "%dMiB"
        - name: ARENA_TRACE_SINK_MEMORY_LIMIT_BYTES
          valueFrom:
            resourceFieldRef:
              containerName: %s
              resource: limits.memory
        resources:
          requests:
            cpu: "__ARENA_NODE_CPU__"
            memory: "%dMi"
          limits:
            memory: "%dMi"
        imagePullPolicy: IfNotPresent
        ports:
        - name: otlp-grpc
          containerPort: %d
        - name: query-http
          containerPort: %d
        readinessProbe:
          httpGet:
            path: /healthz
            port: query-http
          initialDelaySeconds: 1
          periodSeconds: 2
        livenessProbe:
          httpGet:
            path: /healthz
            port: query-http
          initialDelaySeconds: 5
          periodSeconds: 10
`,
		TraceSinkName,
		kubernetesNamespacePlaceholder,
		TraceSinkName,
		TraceSinkName,
		TraceSinkName,
		TraceSinkName,
		logicalArenaNodeImage,
		contract.Retention.MaxSpans,
		contract.Retention.MaxBytes,
		contract.Retention.RequiredSpans,
		contract.Retention.RequiredBytes,
		contract.GoMemLimitMiB,
		TraceSinkName,
		contract.MemoryMiB,
		contract.MemoryMiB,
		TraceSinkOTLPPort,
		TraceSinkQueryPort,
	)
}

// renderTraceSinkService is ClusterIP only: the sink is reachable from the
// collector inside the namespace, and from the operator only through the
// same kubectl port-forward the readiness prober already uses.
func renderTraceSinkService() string {
	return fmt.Sprintf(
		`apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: arena-ctl
spec:
  selector:
    app.kubernetes.io/name: %s
  ports:
  - name: otlp-grpc
    port: %d
    targetPort: otlp-grpc
  - name: query-http
    port: %d
    targetPort: query-http
`,
		TraceSinkName,
		kubernetesNamespacePlaceholder,
		TraceSinkName,
		TraceSinkName,
		TraceSinkOTLPPort,
		TraceSinkQueryPort,
	)
}

func renderOTelDeployment() string {
	return fmt.Sprintf(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: otel-collector
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: otel-collector
    app.kubernetes.io/managed-by: arena-ctl
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: otel-collector
  template:
    metadata:
      labels:
        arena.aiops/owned: "true"
        app.kubernetes.io/name: otel-collector
        app.kubernetes.io/managed-by: arena-ctl
    spec:
      automountServiceAccountToken: false
      containers:
      - name: otel-collector
        image: %s
        resources:
          requests:
            cpu: "__ARENA_OTEL_COLLECTOR_CPU__"
            memory: "__ARENA_OTEL_COLLECTOR_MEMORY__"
        imagePullPolicy: IfNotPresent
        args:
        - --config=/etc/otel/config.yaml
        ports:
        - name: otlp-grpc
          containerPort: 4317
        volumeMounts:
        - name: otel-config
          mountPath: /etc/otel
          readOnly: true
      volumes:
      - name: otel-config
        configMap:
          name: otel-collector-config
`,
		kubernetesNamespacePlaceholder,
		logicalOTelCollectorImage,
	)
}

func renderOTelService() string {
	return fmt.Sprintf(
		`apiVersion: v1
kind: Service
metadata:
  name: otel-collector
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: otel-collector
    app.kubernetes.io/managed-by: arena-ctl
spec:
  selector:
    app.kubernetes.io/name: otel-collector
  ports:
  - name: otlp-grpc
    port: 4317
    targetPort: otlp-grpc
`,
		kubernetesNamespacePlaceholder,
	)
}

func renderTrafficConfigMap(
	raw []byte,
) string {
	indicator, body := yamlLiteral(
		raw,
		"    ",
	)

	return fmt.Sprintf(
		`apiVersion: v1
kind: ConfigMap
metadata:
  name: arena-traffic-config
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: arena-traffic
    app.kubernetes.io/managed-by: arena-ctl
data:
  traffic.json: %s
%s`,
		kubernetesNamespacePlaceholder,
		indicator,
		body,
	)
}

func renderTrafficDeployment() string {
	return fmt.Sprintf(
		`apiVersion: apps/v1
kind: Deployment
metadata:
  name: arena-traffic
  namespace: %s
  labels:
    arena.aiops/owned: "true"
    app.kubernetes.io/name: arena-traffic
    app.kubernetes.io/managed-by: arena-ctl
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: arena-traffic
  template:
    metadata:
      labels:
        arena.aiops/owned: "true"
        app.kubernetes.io/name: arena-traffic
        app.kubernetes.io/managed-by: arena-ctl
    spec:
      automountServiceAccountToken: false
      containers:
      - name: arena-traffic
        image: %s
        resources:
          requests:
            cpu: "__ARENA_TRAFFIC_CPU__"
            memory: "__ARENA_TRAFFIC_MEMORY__"
        imagePullPolicy: IfNotPresent
        command:
        - /arena-traffic
        args:
        - -config
        - /etc/arena/traffic.json
        securityContext:
          allowPrivilegeEscalation: false
          readOnlyRootFilesystem: true
          runAsNonRoot: true
          capabilities:
            drop:
            - ALL
        volumeMounts:
        - name: traffic-config
          mountPath: /etc/arena
          readOnly: true
      volumes:
      - name: traffic-config
        configMap:
          name: arena-traffic-config
`,
		kubernetesNamespacePlaceholder,
		logicalTrafficImage,
	)
}

func serviceEnvironment(
	cfg config.Config,
	queueBacking string,
) []kubernetesEnv {
	values := make(
		map[string]string,
	)

	if cfg.Telemetry.OTelEndpointEnv != "" {
		values[cfg.Telemetry.OTelEndpointEnv] =
			"http://otel-collector:4317"
	}

	if configRequiresQueue(cfg) {
		values["ARENA_REDIS_ADDR"] =
			queueBacking + ":6379"
		values["ARENA_REDIS_POOL_SIZE"] = fmt.Sprintf(
			"%d",
			config.DefaultQueueRedisPoolSize,
		)
	}

	return serviceEnvironmentWithDatastores(
		cfg,
		values,
	)
}

func serviceEnvironmentForAsyncRuntime(
	cfg config.Config,
	asyncRuntime asyncTransportRuntime,
) []kubernetesEnv {
	if asyncRuntime.Provider == "redis_streams" &&
		asyncRuntime.Legacy {
		return serviceEnvironment(
			cfg,
			asyncRuntime.ResourceName,
		)
	}

	if asyncRuntime.Provider == "redis_streams" {
		result := serviceEnvironment(
			cfg,
			asyncRuntime.ResourceName,
		)

		if !configRequiresQueue(cfg) {
			return result
		}

		result = append(
			result,
			kubernetesEnv{
				Name:  "ARENA_ASYNC_TRANSPORT",
				Value: "redis_streams",
			},
		)

		sort.Slice(
			result,
			func(i, j int) bool {
				return result[i].Name <
					result[j].Name
			},
		)

		return result
	}

	values := make(
		map[string]string,
	)

	if cfg.Telemetry.OTelEndpointEnv != "" {
		values[cfg.Telemetry.OTelEndpointEnv] =
			"http://otel-collector:4317"
	}

	if configRequiresQueue(cfg) {
		switch asyncRuntime.Provider {
		case "rabbitmq":
			values["ARENA_ASYNC_TRANSPORT"] =
				"rabbitmq"

			values["ARENA_RABBITMQ_URL"] =
				"amqp://arena:arena@" +
					asyncRuntime.ResourceName +
					":5672/"

		case "kafka":
			values["ARENA_ASYNC_TRANSPORT"] =
				"kafka"

			values["ARENA_KAFKA_BROKERS"] =
				asyncRuntime.ResourceName +
					":9092"

		case "":
		default:
			values["ARENA_ASYNC_TRANSPORT"] =
				asyncRuntime.Provider
		}
	}

	return serviceEnvironmentWithDatastores(
		cfg,
		values,
	)
}

// PostgresDSN is the connection string of a generated world's PostgreSQL
// datastore reached at host. The credentials are fixed, non-secret world
// fixture values; the string is never placed in model-visible material.
func PostgresDSN(host string) string {
	return "postgres://arena:arena@" + host + ":5432/arena?sslmode=disable"
}

// runtimeControlEnabled is the one value that turns the arena-node runtime
// control listener on (intervention.ControlConfigFromEnv).
const runtimeControlEnabled = "enabled"

func serviceEnvironmentWithDatastores(
	cfg config.Config,
	values map[string]string,
) []kubernetesEnv {
	// Every generated arena-node carries the runtime control capability, so
	// a world's identity never depends on which scenario runs in it. The
	// listener binds 127.0.0.1 inside the container only: it is not a
	// declared container port, no Service selects it and it is reachable
	// solely through kubectl exec of the arena-node control subcommand. The
	// intervention registry starts empty in every process, so a world starts
	// with no intervention applied.
	values[intervention.EnvControl] = runtimeControlEnabled

	refs := make(
		[]string,
		0,
		len(cfg.Datastores),
	)

	for ref := range cfg.Datastores {
		refs = append(
			refs,
			ref,
		)
	}

	sort.Strings(refs)

	secretEnv := make(
		[]kubernetesEnv,
		0,
	)

	for _, ref := range refs {
		datastore := cfg.Datastores[ref]

		switch datastore.Kind {
		case "postgres":
			if datastore.DSNEnv != "" {
				values[datastore.DSNEnv] = PostgresDSN(ref)
			}

		case "redis":
			if datastore.AddrEnv != "" {
				values[datastore.AddrEnv] =
					ref + ":6379"
			}

		case "minio":
			if datastore.AddrEnv != "" {
				values[datastore.AddrEnv] =
					ref + ":9000"
			}

			secretName :=
				ref + "-credentials"

			if datastore.AccessKeyEnv != "" {
				secretEnv = append(
					secretEnv,
					kubernetesEnv{
						Name:       datastore.AccessKeyEnv,
						SecretName: secretName,
						SecretKey:  "access-key",
					},
				)
			}

			if datastore.SecretKeyEnv != "" {
				secretEnv = append(
					secretEnv,
					kubernetesEnv{
						Name:       datastore.SecretKeyEnv,
						SecretName: secretName,
						SecretKey:  "secret-key",
					},
				)
			}
		}
	}

	names := make(
		[]string,
		0,
		len(values),
	)

	for name := range values {
		names = append(
			names,
			name,
		)
	}

	sort.Strings(names)

	result := make(
		[]kubernetesEnv,
		0,
		len(names)+len(secretEnv),
	)

	for _, name := range names {
		result = append(
			result,
			kubernetesEnv{
				Name:  name,
				Value: values[name],
			},
		)
	}

	result = append(
		result,
		secretEnv...,
	)

	sort.Slice(
		result,
		func(i, j int) bool {
			return result[i].Name <
				result[j].Name
		},
	)

	return result
}

func configRequiresQueue(
	cfg config.Config,
) bool {
	if len(cfg.Consumers) > 0 {
		return true
	}

	for _, endpoint := range cfg.Endpoints {
		for _, call := range endpoint.Calls {
			if call.Kind == "async_publish" {
				return true
			}
		}
	}

	return false
}

func yamlLiteral(
	raw []byte,
	indent string,
) (string, string) {
	text := string(raw)

	indicator := "|-"

	if strings.HasSuffix(
		text,
		"\n",
	) {
		indicator = "|"
		text = strings.TrimSuffix(
			text,
			"\n",
		)
	}

	if text == "" {
		return indicator, indent + "\n"
	}

	lines := strings.Split(
		text,
		"\n",
	)

	var body strings.Builder

	for _, line := range lines {
		body.WriteString(indent)
		body.WriteString(line)
		body.WriteByte('\n')
	}

	return indicator, body.String()
}
