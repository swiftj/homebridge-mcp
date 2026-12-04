package mcpserver

// registerHomebridgeTools adds the tools backed by the Homebridge UI API.
func registerHomebridgeTools(r *registry, hb Homebridge) {
	registerServerTools(r, hb)
	registerSystemTools(r, hb)
	registerAccessoryTools(r, hb)
	registerLogTools(r, hb)
	registerChildBridgeTools(r, hb)
	registerConfigTools(r, hb)
	registerBackupTools(r, hb)
	registerPluginTools(r, hb)
	registerControlTools(r, hb)
	registerOperationTools(r, hb)
	registerConfigWriteTools(r, hb)
	registerChangeTools(r, hb)
	registerStaleCacheTools(r, hb)
	registerHistoryTools(r, hb)
	registerSceneTools(r, hb)
	registerUpgradeCheckTools(r, hb)
	registerJobTools(r, hb)
	registerUpgradeTools(r, hb)
	registerNotificationTools(r)
	registerAlertTools(r)
	registerInsightTools(r, hb)
	registerAuditTools(r, hb)
}
