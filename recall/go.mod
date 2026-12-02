module m31labs.dev/greenware/recall

go 1.26

require (
	m31labs.dev/corkscrewdb v0.0.0
	m31labs.dev/greenware v0.0.0
	m31labs.dev/greenware/gltf v0.4.0
)

require (
	github.com/BurntSushi/toml v1.6.0 // indirect
	github.com/fsnotify/fsnotify v1.9.0 // indirect
	github.com/klauspost/cpuid/v2 v2.0.9 // indirect
	github.com/odvcencio/gotreesitter v0.58.0 // indirect
	golang.org/x/net v0.52.0 // indirect
	golang.org/x/sys v0.43.0 // indirect
	golang.org/x/text v0.35.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260226221140-a57be14db171 // indirect
	google.golang.org/grpc v1.80.0 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
	lukechampine.com/blake3 v1.4.1 // indirect
	m31labs.dev/arbiter v0.0.0 // indirect
	m31labs.dev/eos v0.2.1-0.20260629152717-af61a9313c41 // indirect
	m31labs.dev/greenware/det v0.1.0 // indirect
	m31labs.dev/mll v0.1.0 // indirect
	m31labs.dev/prism v0.1.2 // indirect
	m31labs.dev/turboquant v0.2.1 // indirect
)

replace (
	m31labs.dev/arbiter => ../../arbiter
	m31labs.dev/corkscrewdb => ../../corkscrewdb
	m31labs.dev/eos => ../../eos
	m31labs.dev/greenware => ..
	m31labs.dev/greenware/det => ../det
	m31labs.dev/greenware/gltf => ../gltf
	m31labs.dev/turboquant => ../../turboquant
)
