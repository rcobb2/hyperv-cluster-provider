package hyperv_winrm

import (
	"github.com/rcobb2/hyperv-cluster-provider/api"
	winrm_helper "github.com/rcobb2/hyperv-cluster-provider/api/winrm-helper"
)

func New(clientConfig *ClientConfig) (*api.Provider, error) {
	return &api.Provider{
		Client: clientConfig,
	}, nil
}

type ClientConfig struct {
	WinRmClient winrm_helper.Client
}
