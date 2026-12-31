package mcp

import "strings"

// Class is what an agent may do with an API operation.
type Class string

const (
	Unclassed Class = ""        // refused until someone classes it
	Read      Class = "read"    // always allowed, filtered
	Change    Class = "change"  // the person approves; a window may cover it
	Confirm   Class = "confirm" // the person approves every time
	Reveal    Class = "reveal"  // never: the answer is sensitive or cannot be filtered
	Self      Class = "self"    // never: it would give the agent a way past these limits
)

var classed = map[Class]string{
	Read: `getSystemStatus getOpenAPI listSystemTasks getHealth getUpgrade whoami
		listAccessKeys listTokens listUsers listGroups listPolicies listAttachments listRoles getIAMSettings simulatePolicy listActions listMyPermissions
		listNodes getNodeMetrics listJoinTokens suggestNodePlaces getAgentUpgrade getNodeFirewall getNodeDocker
		getRegistryInfo listRepositories listImages getLifecyclePolicy previewLifecyclePolicy listRegistryCleanups getStorage listUpstreamCredentials
		listRegistryEvents getImageDetails getRegistryUsage
		getDomainSettings listCertificates checkDomain getBranding getHeartbeat getSMTP
		getCertificate getCertificateChain listCertificateEvents listCertificateRequests listCertificateAuthorities getCertificateAuthority
		getBackupConfig listBackups listKeptBackups getDataProtection getMove getRecovery
		getMesh listAllSecurityGroups listSecurityGroups previewSecurityGroup getSecurityGroup getServiceSecurity checkReachability
		listFirewallDrops listFirewallCounters getIPAM getIPHistory listDNSRecords lookupDNS getNetworkThroughput listPublicPorts
		listFirewallPolicies getEffectiveFirewall getFirewallSSH getFirewallAddressBook listFirewallBlocks
		listProjects listEnvironments getSharedVariables listProjectDeployments listProjectAddresses getProjectIngress getProjectProtection checkProjectPublicPort
		listAllDatabases listDatabaseEngines listDatabases getDatabase getDatabaseMetrics listDatabaseEvents getDatabaseInfo getDatabaseSlowlog
		listDatabaseBackups listPgDatabases listPgRoles getPgRole getPgSchema getPgObject getPgPrivileges listPgExtensions listPgSessions
		listPgSettings getPgReplication listDatabaseSnapshots
		listServices getService listServiceTasks listServiceRevisions listAllServices listServiceDomains listServiceDeployments getDeployment
		getServiceRouting getAutoDeploy checkImage
		listTasks queryLogs listJobs getJob listJobRuns listAllJobs getRun listServiceHealth listIncidents
		getGitSource listServiceBuilds listBuilds listGitSources getBuildSettings
		listGitConnections getGitConnection listGitRepos listGitBranches getGitServer listGitServerDumps
		getEnvironmentMetrics getServiceMetrics exploreMetrics listMetricNames getOverviewMetrics
		getTraffic getEnvironmentTraffic getServiceTraffic getTrafficMap
		getAutoscaling getScalingCharts listScalingEvents listAlertChannels listAlertRules listActiveAlerts listAlertEvents
		listAllMiddlewares listMiddlewares getTraefikSettings validateTraefikCustom
		listAuditEvents listQuotas getQuota getUsage getProjectUsage listCommands
		listProviderAddresses listFloatingIps listProviderLoadBalancers listProviderBalancers listCloudProviders listNodePools listNodePoolEvents listEdges
		listS3Endpoints getS3Endpoint listS3Buckets getS3Usage getServiceS3Bindings
		getReadiness listDnsProviders getDnsProvider listDnsProviderZones queryDns
		listDomains getDomain listDomainNames listDomainRecords listFollowedNames getDomainChallenge getChallengeServer checkChallengeServer
		getGlobalDNS checkGlobalDNS listControllers`,

	Change: `createJoinToken setNodeLabels setNodeSchedulable setNodePool createRejoinToken
		putUpstreamCredential tagImage
		renewCertificate setBranding setBrandingLogo setHeartbeat testHeartbeat setSMTP testSMTP
		requestCertificate updateCertificate verifyCertificate reissueCertificate importCertificate createCertificateRequest
		completeCertificateRequest createCertificateAuthority updateCertificateAuthority testCertificateAuthority
		runBackup retryRecoveryItem
		createSecurityGroup updateSecurityGroup createFirewallPolicy updateFirewallPolicy createFirewallBlock
		createProject updateProject setProjectNodes createEnvironment setSharedVariables setEnvironmentPolicy setProjectIngress
		cutOverProjectIngress setProjectProtection createProtectionValkey
		createDatabase updateDatabase startDatabaseBackup createPgDatabase
		cancelPgSession createDatabaseSnapshot
		applyService scaleService rollbackService addServiceDomain cancelDeployment redeployService setServiceRouting setAutoDeploy
		restartTask runJob cancelRun
		setGitSource startBuild deployBuild setBuildSettings createGitConnection createGitHubAppManifest setGitServer createGitServerDump
		putAutoscaling createAlertChannel updateAlertChannel testAlertChannel createAlertRule updateAlertRule restoreDefaultAlertRules
		createMiddleware updateMiddleware updateTraefikSettings
		setQuota setEnvironmentQuota linkFloatingIp linkProviderBalancer createPoolJoinCommand
		createS3Endpoint updateS3Endpoint createS3Bucket setServiceS3Bindings
		acceptRisk createDnsProvider updateDnsProvider syncDnsProvider
		addDomain updateDomain createDomainRecord updateDomainRecord pointDomain delegateDomainChallenge updateChallengeServer`,

	// Deletes, access control, one-off commands and what moves or replaces the cluster.
	Confirm: `deleteAccessKey deleteToken deleteUser createGroup updateGroup deleteGroup createPolicy updatePolicy deletePolicy attachPolicy
		detachPolicy createRole updateRole deleteRole
		upgradeController deleteNode deleteJoinToken drainNode
		deleteRepository deleteImage putLifecyclePolicy deleteLifecyclePolicy startRegistryCleanup setStorage deleteUpstreamCredential
		setBaseDomain deleteBrandingLogo deleteHeartbeat deleteSMTP
		deleteCertificate revokeCertificate deleteCertificateRequest deleteCertificateAuthority
		setBackupConfig disableBackups purgeKeptBackup startMove cancelMove
		deleteSecurityGroup deleteFirewallPolicy deleteFirewallBlock deleteProject deleteEnvironment
		deleteDatabase setDatabaseNetwork failoverDatabase replaceDatabaseMember deleteDatabaseKey dropPgDatabase dropPgRole terminatePgSession
		deleteService removeServiceDomain deleteDeployWebhook runService applyJob deleteJob
		deleteGitSource deleteGitConnection deleteAutoscaling deleteAlertChannel deleteAlertRule putTraefikCustom deleteMiddleware
		deleteQuota deleteEnvironmentQuota
		createCloudProvider deleteCloudProvider createNodePool updateNodePool deleteNodePool unlinkFloatingIp unlinkProviderBalancer
		deleteS3Endpoint deleteS3Object deleteDnsProvider removeDomain deleteDomainRecord unfollowName cleanupDomainRecords
		setGlobalDNS deleteGlobalDNS unacceptRisk addController removeController handOverController
		setDatabaseKey expireDatabaseKey changePgExtension changePgPrivileges alterPgDatabase cleanNodeDocker setFirewallSSH
		createDeployWebhook upgradeAgents`,

	Reveal: `stream getDatabaseCredentials scanDatabaseKeys getDatabaseKey readPgRows runPgQuery executePgQuery runDatabaseCommand inspectPgArchive
		getGitServerCredentials getRegistryToken exportCertificate downloadBackup getMoveHandover getMoveHandoverBackup
		tailLogs execTask nodeShell startShell getShell stopShell execShell getTraefikConfig getTraefikCustom
		exportAuditEvents exportUsage listS3Objects downloadS3Object uploadS3Object`,

	Self: `completeSetup login logout startDeviceLogin pollDeviceLogin approveDevice assumeRole
		createAccessKey createToken createUser updateUser beginMFA disableMFA enableMFA changePassword putIAMSettings
		createPgRole alterPgRole
		joinNode copyMoveHandover prepareMoveHandover commitMoveHandover reportMoveHandover gitWebhook gitHubAppWebhook completeGitHubApp imageWebhook
		getMcpAuthorization approveMcpAuthorization listMcpConnections revokeMcpConnection endMcpWindow
		listMcpRequests getMcpRequest approveMcpRequest denyMcpRequest`,
}

var classes = func() map[string]Class {
	out := map[string]Class{}
	for class, ids := range classed {
		for _, id := range strings.Fields(ids) {
			out[id] = class
		}
	}
	return out
}()

// ClassOf classes an operation by its OpenAPI operationId.
func ClassOf(op string) Class { return classes[op] }

// ClassedOperations lists every operation named here.
func ClassedOperations() []string {
	out := make([]string, 0, len(classes))
	for id := range classes {
		out = append(out, id)
	}
	return out
}
