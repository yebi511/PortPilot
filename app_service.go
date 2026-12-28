package main

type ApplicationInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type AppService struct {
	emitReady func(ApplicationInfo)
}

// Initialize synchronizes the initial application state with a newly loaded UI.
func (s *AppService) Initialize() ApplicationInfo {
	info := ApplicationInfo{
		Name:    "PortPilot",
		Version: "0.1.0",
	}
	if s.emitReady != nil {
		s.emitReady(info)
	}
	return info
}
