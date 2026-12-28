package agent

import "github.com/ebitengine/purego"

func loadNVML() (*nvmlAPI, error) {
	lib, err := purego.Dlopen("libnvidia-ml.so.1", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, err
	}
	api := &nvmlAPI{}
	reg := func(fn any, name string) bool {
		if _, err := purego.Dlsym(lib, name); err != nil {
			return false
		}
		purego.RegisterLibFunc(fn, lib, name)
		return true
	}
	ok := reg(&api.init, "nvmlInit_v2") &&
		reg(&api.count, "nvmlDeviceGetCount_v2") &&
		reg(&api.handle, "nvmlDeviceGetHandleByIndex_v2") &&
		reg(&api.name, "nvmlDeviceGetName") &&
		reg(&api.utilization, "nvmlDeviceGetUtilizationRates") &&
		reg(&api.memory, "nvmlDeviceGetMemoryInfo") &&
		reg(&api.power, "nvmlDeviceGetPowerUsage") &&
		reg(&api.temperature, "nvmlDeviceGetTemperature")
	if !ok {
		return nil, nil
	}
	reg(&api.memory2, "nvmlDeviceGetMemoryInfo_v2")
	return api, nil
}
