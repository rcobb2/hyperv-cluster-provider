package clusterclient

import (
	"context"

	"github.com/rcobb2/hyperv-cluster-provider/api"
)

// fakeNode records every call; generated to cover all api.Client methods.
// Generated file: do not edit by hand.
type fakeNode struct {
	name string
	rec  *recorder
}

var _ api.Client = (*fakeNode)(nil)

func (f *fakeNode) RemoteFileExists(ctx context.Context, path string) (bool, error) {
	f.rec.add(f.name, "RemoteFileExists")
	var z bool
	return z, nil
}

func (f *fakeNode) RemoteFileDelete(ctx context.Context, path string) error {
	f.rec.add(f.name, "RemoteFileDelete")
	return nil
}

func (f *fakeNode) RemoteFileUpload(ctx context.Context, filePath string, remoteFilePath string) error {
	f.rec.add(f.name, "RemoteFileUpload")
	return nil
}

func (f *fakeNode) CreateOrUpdateIsoImage(ctx context.Context, sourceIsoFilePath string, sourceIsoFilePathHash string, sourceZipFilePath string, sourceZipFilePathHash string, sourceBootFilePath string, sourceBootFilePathHash string, destinationIsoFilePath string, destinationZipFilePath string, destinationBootFilePath string, media api.IsoMediaType, fileSystem api.IsoFileSystemType, volumeName string, resolveDestinationIsoFilePath string, resolveDestinationZipFilePath string, resolveDestinationBootFilePath string) error {
	f.rec.add(f.name, "CreateOrUpdateIsoImage")
	return nil
}

func (f *fakeNode) GetIsoImage(ctx context.Context, resolveDestinationIsoFilePath string) (api.IsoImage, error) {
	f.rec.add(f.name, "GetIsoImage")
	var z api.IsoImage
	return z, nil
}

func (f *fakeNode) VhdExists(ctx context.Context, path string) (api.VhdExists, error) {
	f.rec.add(f.name, "VhdExists")
	var z api.VhdExists
	return z, nil
}

func (f *fakeNode) CreateOrUpdateVhd(ctx context.Context, path string, source string, sourceVm string, sourceDisk int, vhdType api.VhdType, parentPath string, size uint64, blockSize uint32, logicalSectorSize uint32, physicalSectorSize uint32) error {
	f.rec.add(f.name, "CreateOrUpdateVhd")
	return nil
}

func (f *fakeNode) ResizeVhd(ctx context.Context, path string, size uint64) error {
	f.rec.add(f.name, "ResizeVhd")
	return nil
}

func (f *fakeNode) GetVhd(ctx context.Context, path string) (api.Vhd, error) {
	f.rec.add(f.name, "GetVhd")
	var z api.Vhd
	return z, nil
}

func (f *fakeNode) ResetVhdDiskIdentifier(ctx context.Context, path string) error {
	f.rec.add(f.name, "ResetVhdDiskIdentifier")
	var z error
	return z
}

func (f *fakeNode) DeleteVhd(ctx context.Context, path string) error {
	f.rec.add(f.name, "DeleteVhd")
	return nil
}

func (f *fakeNode) VmExists(ctx context.Context, name string) (api.VmExists, error) {
	f.rec.add(f.name, "VmExists")
	var z api.VmExists
	return z, nil
}

func (f *fakeNode) CreateVm(ctx context.Context, name string, path string, generation int, automaticCriticalErrorAction api.CriticalErrorAction, automaticCriticalErrorActionTimeout int32, automaticStartAction api.StartAction, automaticStartDelay int32, automaticStopAction api.StopAction, checkpointType api.CheckpointType, dynamicMemory bool, guestControlledCacheTypes bool, highMemoryMappedIoSpace uint64, lockOnDisconnect api.OnOffState, lowMemoryMappedIoSpace uint32, memoryMaximumBytes int64, memoryMinimumBytes int64, memoryStartupBytes int64, notes string, processorCount int64, smartPagingFilePath string, snapshotFileLocation string, staticMemory bool) error {
	f.rec.add(f.name, "CreateVm")
	return nil
}

func (f *fakeNode) GetVm(ctx context.Context, name string) (api.Vm, error) {
	f.rec.add(f.name, "GetVm")
	var z api.Vm
	return z, nil
}

func (f *fakeNode) UpdateVm(ctx context.Context, name string, automaticCriticalErrorAction api.CriticalErrorAction, automaticCriticalErrorActionTimeout int32, automaticStartAction api.StartAction, automaticStartDelay int32, automaticStopAction api.StopAction, checkpointType api.CheckpointType, dynamicMemory bool, guestControlledCacheTypes bool, highMemoryMappedIoSpace uint64, lockOnDisconnect api.OnOffState, lowMemoryMappedIoSpace uint32, memoryMaximumBytes int64, memoryMinimumBytes int64, memoryStartupBytes int64, notes string, processorCount int64, smartPagingFilePath string, snapshotFileLocation string, staticMemory bool) error {
	f.rec.add(f.name, "UpdateVm")
	return nil
}

func (f *fakeNode) DeleteVm(ctx context.Context, name string) error {
	f.rec.add(f.name, "DeleteVm")
	return nil
}

func (f *fakeNode) CreateVmDvdDrive(ctx context.Context, vmName string, controllerNumber int, controllerLocation int, path string, resourcePoolName string) error {
	f.rec.add(f.name, "CreateVmDvdDrive")
	return nil
}

func (f *fakeNode) GetVmDvdDrives(ctx context.Context, vmName string) ([]api.VmDvdDrive, error) {
	f.rec.add(f.name, "GetVmDvdDrives")
	var z []api.VmDvdDrive
	return z, nil
}

func (f *fakeNode) UpdateVmDvdDrive(ctx context.Context, vmName string, controllerNumber int, controllerLocation int, toControllerNumber int, toControllerLocation int, path string, resourcePoolName string) error {
	f.rec.add(f.name, "UpdateVmDvdDrive")
	return nil
}

func (f *fakeNode) DeleteVmDvdDrive(ctx context.Context, vmName string, controllerNumber int, controllerLocation int) error {
	f.rec.add(f.name, "DeleteVmDvdDrive")
	return nil
}

func (f *fakeNode) CreateOrUpdateVmDvdDrives(ctx context.Context, vmName string, dvdDrives []api.VmDvdDrive) error {
	f.rec.add(f.name, "CreateOrUpdateVmDvdDrives")
	return nil
}

func (f *fakeNode) CreateOrUpdateVmFirmware(ctx context.Context, vmName string, bootOrders []api.Gen2BootOrder, enableSecureBoot api.OnOffState, secureBootTemplate string, preferredNetworkBootProtocol api.IPProtocolPreference, consoleMode api.ConsoleModeType, pauseAfterBootFailure api.OnOffState) error {
	f.rec.add(f.name, "CreateOrUpdateVmFirmware")
	return nil
}

func (f *fakeNode) GetVmFirmware(ctx context.Context, vmName string) (api.VmFirmware, error) {
	f.rec.add(f.name, "GetVmFirmware")
	var z api.VmFirmware
	return z, nil
}

func (f *fakeNode) GetNoVmFirmwares(ctx context.Context) []api.VmFirmware {
	f.rec.add(f.name, "GetNoVmFirmwares")
	var z []api.VmFirmware
	return z
}

func (f *fakeNode) GetVmFirmwares(ctx context.Context, vmName string) ([]api.VmFirmware, error) {
	f.rec.add(f.name, "GetVmFirmwares")
	var z []api.VmFirmware
	return z, nil
}

func (f *fakeNode) CreateOrUpdateVmFirmwares(ctx context.Context, vmName string, vmFirmwares []api.VmFirmware) error {
	f.rec.add(f.name, "CreateOrUpdateVmFirmwares")
	return nil
}

func (f *fakeNode) CreateVmHardDiskDrive(ctx context.Context, vmName string, controllerType api.ControllerType, controllerNumber int32, controllerLocation int32, path string, diskNumber uint32, resourcePoolName string, supportPersistentReservations bool, maximumIops uint64, minimumIops uint64, qosPolicyId string, overrideCacheAttributes api.CacheAttributes) error {
	f.rec.add(f.name, "CreateVmHardDiskDrive")
	return nil
}

func (f *fakeNode) GetVmHardDiskDrives(ctx context.Context, vmName string) ([]api.VmHardDiskDrive, error) {
	f.rec.add(f.name, "GetVmHardDiskDrives")
	var z []api.VmHardDiskDrive
	return z, nil
}

func (f *fakeNode) UpdateVmHardDiskDrive(ctx context.Context, vmName string, controllerNumber int32, controllerLocation int32, controllerType api.ControllerType, toControllerNumber int32, toControllerLocation int32, path string, diskNumber uint32, resourcePoolName string, supportPersistentReservations bool, maximumIops uint64, minimumIops uint64, qosPolicyId string, overrideCacheAttributes api.CacheAttributes) error {
	f.rec.add(f.name, "UpdateVmHardDiskDrive")
	return nil
}

func (f *fakeNode) DeleteVmHardDiskDrive(ctx context.Context, vmname string, controllerNumber int32, controllerLocation int32) error {
	f.rec.add(f.name, "DeleteVmHardDiskDrive")
	return nil
}

func (f *fakeNode) CreateOrUpdateVmHardDiskDrives(ctx context.Context, vmName string, hardDiskDrives []api.VmHardDiskDrive) error {
	f.rec.add(f.name, "CreateOrUpdateVmHardDiskDrives")
	return nil
}

func (f *fakeNode) GetVmIntegrationServices(ctx context.Context, vmName string) ([]api.VmIntegrationService, error) {
	f.rec.add(f.name, "GetVmIntegrationServices")
	var z []api.VmIntegrationService
	return z, nil
}

func (f *fakeNode) EnableVmIntegrationService(ctx context.Context, vmName string, name string) error {
	f.rec.add(f.name, "EnableVmIntegrationService")
	return nil
}

func (f *fakeNode) DisableVmIntegrationService(ctx context.Context, vmName string, name string) error {
	f.rec.add(f.name, "DisableVmIntegrationService")
	return nil
}

func (f *fakeNode) CreateOrUpdateVmIntegrationServices(ctx context.Context, vmName string, integrationServices []api.VmIntegrationService) error {
	f.rec.add(f.name, "CreateOrUpdateVmIntegrationServices")
	return nil
}

func (f *fakeNode) CreateVmNetworkAdapter(ctx context.Context, vmName string, name string, switchName string, managementOs bool, isLegacy bool, dynamicMacAddress bool, staticMacAddress string, macAddressSpoofing api.OnOffState, dhcpGuard api.OnOffState, routerGuard api.OnOffState, portMirroring api.PortMirroring, ieeePriorityTag api.OnOffState, vmqWeight int, iovQueuePairsRequested int, iovInterruptModeration api.IovInterruptModerationValue, iovWeight int, ipsecOffloadMaximumSecurityAssociation int, maximumBandwidth int, minimumBandwidthAbsolute int, minimumBandwidthWeight int, mandatoryFeatureId []string, resourcePoolName string, testReplicaPoolName string, testReplicaSwitchName string, virtualSubnetId int, allowTeaming api.OnOffState, notMonitoredInCluster bool, stormLimit int, dynamicIpAddressLimit int, deviceNaming api.OnOffState, fixSpeed10G api.OnOffState, packetDirectNumProcs int, packetDirectModerationCount int, packetDirectModerationInterval int, vrssEnabled bool, vmmqEnabled bool, vmmqQueuePairs int, vlanAccess bool, vlanId int) error {
	f.rec.add(f.name, "CreateVmNetworkAdapter")
	return nil
}

func (f *fakeNode) WaitForVmNetworkAdaptersIps(ctx context.Context, vmName string, timeout uint32, pollPeriod uint32, vmNetworkAdaptersWaitForIps []api.VmNetworkAdapterWaitForIp) error {
	f.rec.add(f.name, "WaitForVmNetworkAdaptersIps")
	return nil
}

func (f *fakeNode) GetVmNetworkAdapters(ctx context.Context, vmName string, networkAdaptersWaitForIps []api.VmNetworkAdapterWaitForIp) ([]api.VmNetworkAdapter, error) {
	f.rec.add(f.name, "GetVmNetworkAdapters")
	var z []api.VmNetworkAdapter
	return z, nil
}

func (f *fakeNode) UpdateVmNetworkAdapter(ctx context.Context, vmName string, index int, name string, switchName string, managementOs bool, isLegacy bool, dynamicMacAddress bool, staticMacAddress string, macAddressSpoofing api.OnOffState, dhcpGuard api.OnOffState, routerGuard api.OnOffState, portMirroring api.PortMirroring, ieeePriorityTag api.OnOffState, vmqWeight int, iovQueuePairsRequested int, iovInterruptModeration api.IovInterruptModerationValue, iovWeight int, ipsecOffloadMaximumSecurityAssociation int, maximumBandwidth int, minimumBandwidthAbsolute int, minimumBandwidthWeight int, mandatoryFeatureId []string, resourcePoolName string, testReplicaPoolName string, testReplicaSwitchName string, virtualSubnetId int, allowTeaming api.OnOffState, notMonitoredInCluster bool, stormLimit int, dynamicIpAddressLimit int, deviceNaming api.OnOffState, fixSpeed10G api.OnOffState, packetDirectNumProcs int, packetDirectModerationCount int, packetDirectModerationInterval int, vrssEnabled bool, vmmqEnabled bool, vmmqQueuePairs int, vlanAccess bool, vlanId int) error {
	f.rec.add(f.name, "UpdateVmNetworkAdapter")
	return nil
}

func (f *fakeNode) DeleteVmNetworkAdapter(ctx context.Context, vmName string, index int) error {
	f.rec.add(f.name, "DeleteVmNetworkAdapter")
	return nil
}

func (f *fakeNode) CreateOrUpdateVmNetworkAdapters(ctx context.Context, vmName string, networkAdapters []api.VmNetworkAdapter) error {
	f.rec.add(f.name, "CreateOrUpdateVmNetworkAdapters")
	return nil
}

func (f *fakeNode) CreateOrUpdateVmProcessor(ctx context.Context, vmName string, compatibilityForMigrationEnabled bool, compatibilityForOlderOperatingSystemsEnabled bool, hwThreadCountPerCore int64, maximum int64, reserve int64, relativeWeight int32, maximumCountPerNumaNode int32, maximumCountPerNumaSocket int32, enableHostResourceProtection bool, exposeVirtualizationExtensions bool) error {
	f.rec.add(f.name, "CreateOrUpdateVmProcessor")
	return nil
}

func (f *fakeNode) GetVmProcessors(ctx context.Context, vmName string) ([]api.VmProcessor, error) {
	f.rec.add(f.name, "GetVmProcessors")
	var z []api.VmProcessor
	return z, nil
}

func (f *fakeNode) CreateOrUpdateVmProcessors(ctx context.Context, vmName string, vmProcessors []api.VmProcessor) error {
	f.rec.add(f.name, "CreateOrUpdateVmProcessors")
	return nil
}

func (f *fakeNode) GetVmStatus(ctx context.Context, vmName string) (api.VmStatus, error) {
	f.rec.add(f.name, "GetVmStatus")
	var z api.VmStatus
	return z, nil
}

func (f *fakeNode) UpdateVmStatus(ctx context.Context, vmName string, timeout uint32, pollPeriod uint32, state api.VmState) error {
	f.rec.add(f.name, "UpdateVmStatus")
	return nil
}

func (f *fakeNode) VMSwitchExists(ctx context.Context, name string) (api.VmSwitchExists, error) {
	f.rec.add(f.name, "VMSwitchExists")
	var z api.VmSwitchExists
	return z, nil
}

func (f *fakeNode) CreateVMSwitch(ctx context.Context, name string, notes string, allowManagementOS bool, embeddedTeamingEnabled bool, iovEnabled bool, packetDirectEnabled bool, bandwidthReservationMode api.VMSwitchBandwidthMode, switchType api.VMSwitchType, netAdapterNames []string, defaultFlowMinimumBandwidthAbsolute int64, defaultFlowMinimumBandwidthWeight int64, defaultQueueVmmqEnabled bool, defaultQueueVmmqQueuePairs int32, defaultQueueVrssEnabled bool) error {
	f.rec.add(f.name, "CreateVMSwitch")
	return nil
}

func (f *fakeNode) GetVMSwitch(ctx context.Context, name string) (api.VmSwitch, error) {
	f.rec.add(f.name, "GetVMSwitch")
	var z api.VmSwitch
	return z, nil
}

func (f *fakeNode) UpdateVMSwitch(ctx context.Context, oldName string, name string, notes string, allowManagementOS bool, switchType api.VMSwitchType, netAdapterNames []string, defaultFlowMinimumBandwidthAbsolute int64, defaultFlowMinimumBandwidthWeight int64, defaultQueueVmmqEnabled bool, defaultQueueVmmqQueuePairs int32, defaultQueueVrssEnabled bool) error {
	f.rec.add(f.name, "UpdateVMSwitch")
	return nil
}

func (f *fakeNode) DeleteVMSwitch(ctx context.Context, name string) error {
	f.rec.add(f.name, "DeleteVMSwitch")
	return nil
}
