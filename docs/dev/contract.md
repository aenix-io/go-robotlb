# Contract

What go-robotlb must do (`M-` items) and must never do (`N-` items). Tests are the specification: each item lists the tests that pin it, and a test name states the behaviour as a sentence. A test is a Go test, or a case of the chart's helm-unittest suites written as its suite file and its `it:` name.

Each item has a status line and a tests line:

- `Status: covered`: the listed tests pin the whole item.
- `Status: pending (<what is missing>)`: some or all of the item has no test yet; the tests line lists what exists, or `none`.

`hack/check-contract.sh` checks this file against the tests; its header lists every way the check fails. It prints the pending items, and with `CONTRACT_STRICT=1` fails on them: before a release every item is covered. With `CONTRACT_BASE` set to the base of a pull request, a test this file lists there must still be listed by some item as long as the test exists, and every item it has there must still be in it. An item's ID stays for good: a promise that no longer holds is rewritten under its ID, not removed.

Every `N-` item is also proven by mutation: the pull request that covers it shows that disabling the guard turns the listed test red.

## S. Which services are served

### M-S1

Services of `type: LoadBalancer` are reconciled, unless they are paused (M-S3), when their `spec.loadBalancerClass` is the configured class (`robotlb.aenix.io/hetzner` by default) or `robotlb`, and when they have no class while `handle-unclassed` is on. On top of that, the label `service.kubernetes.io/service-proxy-name` decides, in one of two ways:

- With `service-proxy-name` empty, the default, a service is reconciled only when it does not have the label. A service that has it with any value, the empty one included, is not served.
- With `service-proxy-name` set, a service is reconciled only when it has the label with exactly that value. A service without the label is not served.

Status: covered

Tests: `TestServiceOfTheConfiguredClassIsReconciled`, `TestServiceOfClassRobotlbIsReconciled`, `TestServiceWithoutClassIsReconciledWhenUnclassedServicesAreHandled`, `TestServiceWhoseProxyLabelEqualsTheConfiguredNameIsReconciled`, `TestServiceTheClusterProxyDoesNotServeGetsNoRequestNoFinalizerNoStatusAndNoEvent`, `TestE2EServiceGetsABalancerTheFinalizerAndAStatus`, `TestServiceGetsABalancerOnTheNodesAndLosesItWhenDeleted`, `TestBalancerAnOldInstallationLeftIsAdoptedNotRecreated`

### M-S2

A service the controller owns, one that carries the `robotlb/finalizer` finalizer, is released when it is deleted or stops being one the controller serves: its balancers are deleted, then its managed certificates that nobody else uses (M-L9), its memo record is dropped, and that finalizer alone is removed. Before any balancer is deleted, a service that is not being deleted loses the `status.loadBalancer.ingress` entries that hold an address of those balancers, public or private, whatever its type and class; the entries of another controller stay, and the status of a service being deleted is left alone. When that status write fails, nothing is deleted and the release is retried. A balancer deleted or unlabelled by hand is not listed, so its addresses stay in the status.

Status: covered

Tests: `TestDeletedServiceIsReleasedAndLosesOnlyOurFinalizer`, `TestServiceThatStopsBeingALoadBalancerIsReleasedAndItsStatusLeftAlone`, `TestServiceWithoutClassIsReleasedAndItsStatusClearedWhenUnclassedServicesStopBeingHandled`, `TestReleaseForgetsTheMemo`, `TestDeletedServiceIsReleasedAndItsStatusLeftAlone`, `TestE2EServiceThatStopsBeingALoadBalancerIsReleased`, `TestE2EDeletingTheServiceRemovesTheBalancerThenTheFinalizer`, `TestMissingServiceIsNotAnError`, `TestReleaseThatFailsKeepsTheFinalizerAndRaisesAnEvent`, `TestServiceGetsABalancerOnTheNodesAndLosesItWhenDeleted`, `TestReleaseOfAServiceOfAnotherClassKeepsOtherControllersIngress`, `TestReleaseClearsOnlyTheIngressEntriesOfTheServicesBalancers`, `TestFailedStatusClearDeletesNothingAndTheRetryClearsIt`, `TestReleaseHandsEveryAddressToTheHookBeforeAnyDelete`, `TestReleaseWhoseHookFailsDeletesNothing`, `TestCertificatesInUseRaiseAWarningNamingThemAndTheirUsers`, `TestReleaseKeepsAnIngressEntryWrittenMeanwhile`, `TestReleaseThatFindsNoBalancerLeavesTheStatusAsItIs`, `TestOwnedServiceTheClusterProxyStopsServingIsReleasedAndItsStatusCleared`, `TestE2ELabelChangeAloneReleasesTheServiceAndServesItAgain`

### M-S3

A reconcile that reads a service annotated `robotlb/paused: "true"` leaves it alone: it adds no finalizer, and makes no Hetzner request, no status write and no event for it, whatever else the service asks for, even what would be rejected, since its settings carry the pause and nothing else. Such a reconcile raises no Warning and resets no wait (M-K1, M-C4, M-L9). A finalizer it already has stays. The pause only suppresses reconciles: a paused service that is deleted, or stops being served, is still released (M-S2), and once a reconcile has seen the pause, the first reconcile after the pause is not skipped by the memo. `robotlb/paused` is `true` or `false`, `false` by default; any other value is rejected together with the service's other invalid settings.

Status: covered

Tests: `TestPausedServiceGetsPausedSettingsWhateverElseItAsks`, `TestPausedAnnotationIsExactlyTrueOrFalse`, `TestEveryInvalidSettingIsReportedTogetherWithTheSourceRanges`, `TestServiceWithoutAnnotationsTakesTheConfiguredDefaults`, `TestPausedServiceGetsNoRequestNoFinalizerNoStatusAndNoEvent`, `TestPausedServiceIsStillReleasedWhenDeletedOrNoLongerServed`, `TestOwnedServiceTheClusterProxyStopsServingIsReleasedAndItsStatusCleared`, `TestFirstReconcileAfterThePauseIsNotSkippedByTheMemo`, `TestReconcileThatReadsThePauseRaisesNoWarningAndResetsNoWait`, `TestPausedServiceIsUntouched`, `TestPausesFailuresAndFailedReleasesKeepWhatTheControllerRemembers`

### N-S1

A service of another class that does not carry the `robotlb/finalizer` finalizer gets no Hetzner request, no finalizer, no status write and no event.

Status: covered

Tests: `TestServiceOfAnotherClassGetsNoRequestNoFinalizerNoStatusAndNoEvent`, `TestE2EServiceOfAnotherClassMakesNoRequest`, `TestServiceOfAnotherClassIsUntouched`, `TestServiceOfAnotherClassIsUntouchedWhateverItsProxyLabel`

### N-S2

With `handle-unclassed=false`, a service without a class is not touched.

Status: covered

Tests: `TestServiceWithoutClassIsUntouchedWhenUnclassedServicesAreNotHandled`

### N-S3

The finalizer is never added to a service that is not reconciled.

Status: covered

Tests: `TestServiceThatIsNotALoadBalancerGetsNoFinalizer`, `TestDeletingServiceWithoutOurFinalizerIsUntouched`, `TestServiceOfAnotherClassGetsNoRequestNoFinalizerNoStatusAndNoEvent`, `TestServiceWithoutClassIsUntouchedWhenUnclassedServicesAreNotHandled`, `TestServiceTheClusterProxyDoesNotServeGetsNoRequestNoFinalizerNoStatusAndNoEvent`

### N-S4

A release never gets stuck: it completes when the annotations do not parse, when Hetzner has no balancer for the service, and when several balancers carry the service's UID label.

Status: covered

Tests: `TestReleaseDeletesEveryBalancerLabelledWithTheServiceUID`, `TestReleaseWithoutABalancerSucceeds`, `TestReleaseStillDeletesTheOtherBalancersWhenOneCannotBeDeleted`, `TestReleaseDeletesLabelledBalancersPastTheFirstPageOfTheList`, `TestReleaseIgnoresAnnotationsThatDoNotParse`

### N-S5

A service of `type: LoadBalancer` that its `service.kubernetes.io/service-proxy-name` label, or the lack of it, keeps from being served (M-S1) and that does not carry the `robotlb/finalizer` finalizer gets no Hetzner request, no finalizer, no status write and no event, whatever its class.

Status: covered

Tests: `TestServiceTheClusterProxyDoesNotServeGetsNoRequestNoFinalizerNoStatusAndNoEvent`, `TestServiceOfAnotherClassIsUntouchedWhateverItsProxyLabel`, `TestE2EServiceWithAProxyLabelMakesNoRequest`

### M-S4

A reconcile that reads a Service as NotFound, or finds it without the controller's finalizer when it is being deleted or is no longer served, forgets the memo record, per-service history and service gauges for that NamespacedName, also when the UID is no longer available. A read error other than NotFound leaves this state unchanged. It makes no Hetzner request and deletes no balancer. A Service recreated under the same name drops the previous UID's records.

Status: covered

Tests: `TestServiceWithoutFinalizerForgetsStateByName`, `TestRecreatedServiceReplacesStateOfPreviousUID`, `TestGetErrorKeepsPerServiceState`, `TestReleaseHistoryIsForgottenByName`, `TestClusterIPServiceLeavesNoNameIndex`, `TestMissingServiceIsNotAnError`, `TestServiceOfAnotherClassGetsNoRequestNoFinalizerNoStatusAndNoEvent`

## O. Balancer ownership and names

### M-O1

The balancer of a service is found by the `robotlb/service-uid` label and created with it. Without the `robotlb/balancer` annotation its name is `<service>.<namespace>`, prefixed with `<cluster>.` when a cluster name is set; a name longer than 128 characters is cut and ends in `-` and the 16 hex digits of the FNV-1a 64 hash of the whole name (vectors `""`, `"a"`, `"foobar"`). The `robotlb/balancer` name is used as is. The legacy name is the bare service name, without the cluster name; a service with the `robotlb/balancer` annotation has none. Several balancers carrying the label are an error and none of them is changed. When a later step fails, the reconcile still returns the balancer it found.

Status: covered

Tests: `TestDefaultNameIsServiceDotNamespaceAndTheLegacyNameIsTheService`, `TestDefaultNameStartsWithTheClusterNameWhenOneIsSet`, `TestExplicitNameIsUsedAsIsWithoutClusterNameOrLegacyName`, `TestDefaultNameOfExactly128CharactersIsKept`, `TestDefaultNameLongerThan128CharactersEndsInTheHashOfTheWholeName`, `TestDefaultNamesThatShareTheFirst111CharactersStayDistinct`, `TestHashIsFNV1a64InSixteenLowercaseHexDigits`, `TestServiceWithoutABalancerGetsOneCreatedWithItsNameLabelTypeLocationAndAlgorithm`, `TestBalancerLabelledWithTheServiceUIDIsUsedWhateverItsName`, `TestSeveralBalancersLabelledWithTheServiceUIDAreAnErrorAndGetNoChange`, `TestResultCarriesTheBalancerIDNameAndAddresses`, `TestFailedReconcileStillReturnsTheBalancerItFound`, `TestBalancerIsNamedServiceDotNamespaceAfterTheClusterName`, `TestBalancerNameFromTheAnnotationIsUsedAsIsWithoutALegacyName`, `TestBalancerLabelledForTheServiceIsUsedWhateverItsName`

### M-O2

An unlabelled balancer under the legacy name or the default name is adopted when all its targets are IPs and at least one of them is a node of the service. Adoption keeps its name and its other labels. The legacy name is tried before the default name.

Status: covered

Tests: `TestUnlabelledBalancerUnderTheNameIsAdoptedKeepingItsNameAndLabels`, `TestUnlabelledBalancerUnderTheLegacyNameIsAdoptedKeepingItsName`, `TestLegacyNameIsTriedBeforeTheName`, `TestE2EUnlabelledBalancerOnTheServiceNodesIsAdoptedWithItsID`, `TestBalancerAnOldInstallationLeftIsAdoptedNotRecreated`

### N-O1

A balancer without this service's UID label is never deleted or changed, except that adoption (M-O2) adds the label to it; the lookup for a release never goes by name.

Status: covered

Tests: `TestReleaseNeverLooksUpOrDeletesABalancerByName`, `TestReleaseDeletesEveryBalancerLabelledWithTheServiceUID`, `TestBalancerUnderTheNameLabelledForAnotherServiceIsForeignAndNamesItsOwner`, `TestBalancerUnderTheLegacyNameLabelledForAnotherServiceIsSkipped`, `TestBalancerWithServerOrLabelSelectorTargetsIsNotAdopted`, `TestBalancerWhoseTargetsAreNotNodesOfTheServiceIsNotAdopted`, `TestUnlabelledBalancerIsNotAdoptedOrSkippedWhileTheServiceHasNoNodes`, `TestUnrecognisedBalancerUnderTheLegacyNameIsSkipped`, `TestTwoBalancersUnderTheNameAreAnErrorAndGetNoChange`, `TestEmptyNameNeverAdoptsTheBalancersAnEmptyNameFilterLists`, `TestLegacyNameIsTriedBeforeTheName`, `TestTwoServicesReconciledAtOnceNeverBothTakeOneUnlabelledBalancer`

### N-O2

A balancer labelled with another UID is never taken, even when its name matches; the event names its owner.

Status: covered

Tests: `TestBalancerUnderTheNameLabelledForAnotherServiceIsForeignAndNamesItsOwner`, `TestBalancerUnderTheLegacyNameLabelledForAnotherServiceIsSkipped`, `TestTwoServicesNeverShareABalancer`, `TestForeignBalancerEventNamesTheOwner`, `TestE2EForeignAndUnrecognisedBalancersStayUntouched`, `TestTwoServicesReconciledAtOnceNeverBothTakeOneUnlabelledBalancer`

### N-O3

A balancer is not adopted when it has server or label_selector targets, when its targets are not nodes of the service, or while the service has no nodes.

Status: covered

Tests: `TestBalancerWithServerOrLabelSelectorTargetsIsNotAdopted`, `TestBalancerWhoseTargetsAreNotNodesOfTheServiceIsNotAdopted`, `TestUnlabelledBalancerIsNotAdoptedOrSkippedWhileTheServiceHasNoNodes`, `TestUnrecognisedBalancerUnderTheLegacyNameIsSkipped`, `TestUnrecognisedBalancerEventSaysHowToHandItOver`, `TestBalancerUnrecognisableWithoutNodesEventSaysToWaitForNodes`

### N-O4

Once created, a balancer is never renamed and never changes location, even when the annotations change.

Status: covered

Tests: `TestExistingBalancerIsNeverRenamedOrMoved`, `TestBalancerLabelledWithTheServiceUIDIsUsedWhateverItsName`, `TestUnlabelledBalancerUnderTheNameIsAdoptedKeepingItsNameAndLabels`, `TestUnlabelledBalancerUnderTheLegacyNameIsAdoptedKeepingItsName`

### N-O5

Two services never share one balancer, also when they are reconciled at the same time: a service looks the balancer up by name and adopts it while holding the adoption token, which one service holds at a time, so it reads the label that another one's adoption wrote, and a service waiting for the token gives up when its reconcile's context ends. A service whose balancer already carries its label never waits for the token. This holds within one controller process; with leader election off, more than one replica is unsupported.

Status: covered

Tests: `TestTwoServicesNeverShareABalancer`, `TestBalancerUnderTheNameLabelledForAnotherServiceIsForeignAndNamesItsOwner`, `TestTwoServicesReconciledAtOnceNeverBothTakeOneUnlabelledBalancer`, `TestServiceWaitingForAnotherServicesLookupGivesUpWithItsContext`, `TestServiceWithALabelledBalancerNeverWaitsForAnotherServicesNameLookup`

## C. Targets

### M-C1

Under `externalTrafficPolicy: Cluster` the targets are every admitted node. Under `Local` they are the nodes of the service's EndpointSlices whose endpoints are ready, or serving and terminating, an unset ready or serving condition counting as true and an unset terminating one as false. With `dynamic-node-selector=false` the policy does not choose the targets: they are every admitted node under either policy. `robotlb/node-selector` filters on top of each.

Status: covered

Tests: `TestClusterModeTakesEveryAdmittedNode`, `TestLocalModeTakesTheAdmittedNodesThatHostEndpoints`, `TestSelectorOnlyModeTakesEveryAdmittedNodeWhateverTheEndpoints`, `TestNodeSelectorFiltersTheNodesOfEveryMode`, `TestEmptyNodeSelectorFiltersNothing`, `TestNodeWithoutExclusionsIsAdmitted`, `TestSliceNodesTakesEndpointsThatAreReadyOrServingAndTerminating`, `TestSliceNodesDropsEndpointsWithoutANodeName`, `TestSliceNodesTakesANodeWithOneEligibleEndpointAmongOthers`, `TestTargetsModeFollowsTheExternalTrafficPolicy`, `TestWithoutDynamicNodeSelectorTargetsAreChosenByTheSelectorOnly`, `TestNodeSelectorAnnotationIsALabelSelector`, `TestEmptyNodeSelectorAnnotationSelectsEveryNode`, `TestClusterPolicyTargetsEveryAdmittedNode`, `TestLocalPolicyTargetsOnlyTheNodesOfTheServicesReadyEndpoints`, `TestNodeSelectorFiltersTargets`, `TestNodeEventEnqueuesEveryServiceThatIsOursOrOwned`, `TestEndpointSliceEventEnqueuesItsService`

### M-C2

Target addresses are `InternalIP` when the balancer is in a private network and `ExternalIP` otherwise; in a network only IPv4 addresses are targets.

Status: covered

Tests: `TestPrivateAddressesAreTheIPv4InternalIPsOnly`, `TestPublicAddressesAreTheExternalIPsOfBothFamilies`, `TestANodeContributesEachOfItsAddresses`, `TestAddressesSkipValuesThatAreNotIPs`, `TestNetworkAnnotationNamesThePrivateNetwork`, `TestConfiguredNetworkAppliesWithoutNetworkAnnotation`, `TestEmptyNetworkAnnotationTurnsTheConfiguredNetworkOff`, `TestWithoutANetworkTheBalancerTargetsPublicAddresses`, `TestPrivateNetworkTargetsInternalIPv4AddressesOnly`, `TestPublicBalancerTargetsExternalAddressesOfBothFamilies`, `TestServiceGetsABalancerOnTheNodesAndLosesItWhenDeleted`

### M-C3

Targets are sorted as strings, deduplicated, and cut to the limit of the balancer type the service asks for, less the server and label selector targets the balancer has; the reconcile reports how many it left out, and the service gets a Warning event with their number (M-K1).

Status: covered

Tests: `TestTargetsAreSortedDeduplicatedAndCutToTheLimitOfTheWantedType`, `TestMaxTargetsReturnsTheTargetLimitOfTheBalancerType`, `TestMaxTargetsOfAnUnknownTypeIsAnErrorNamingIt`, `TestMaxTargetsAsksHetznerOncePerType`, `TestPlanSortsAddressesAsStrings`, `TestPlanDropsDuplicates`, `TestPlanCutsToTheLimitAndCountsTheUniqueAddressesItDropped`, `TestPlanAtTheLimitDropsNothing`, `TestPlanOfNoAddressesIsEmpty`, `TestAddressesAreInCanonicalFormSoThatPlanDeduplicatesThem`, `TestServerAndLabelSelectorTargetsCountAgainstTheLimit`, `TestServerAndLabelSelectorTargetsFillingTheLimitLeaveNoRoomForIPTargets`, `TestTargetsReachTheBalancerUnplannedPastTheLimitOfTheType`, `TestTargetsTheLimitLeftOutRaiseOneEventNamingTheirCountAndTheType`, `TestNoTargetLeftOutRaisesNoEvent`, `TestExistingBalancerIsLeftAsItIsWhenTheTypeLookupFails`, `TestWarningsRepeatOncePerResyncWhileTheConditionLasts`, `TestWarningsAreNotRaisedOnBackoffStepsOrWatchEvents`

### M-C4

The IP targets of a balancer become the planned ones: the others are removed and the missing ones added, and `target_already_defined` counts as added. A target Hetzner rejects for good is logged and skipped while the rest are still added, and the reconcile reports targets as missing: the service gets a Warning event with their number (M-K1), and is reconciled again after 30 seconds, then after waits that double while targets stay missing, never longer than the resync interval. The controller keeps the wait only while it runs: a successful reconcile that finds no target missing, a release that completes, name-based cleanup (M-S4), a restart or a change of leader starts it over. When none of a non-empty plan is present, the reconcile fails. Any other error on a target, the rate limit included, ends the reconcile.

Status: covered

Tests: `TestIPTargetsNotPlannedAreRemovedAndMissingOnesAdded`, `TestTargetAlreadyDefinedCountsAsPresent`, `TestTargetRejectedWithAPermanentErrorIsLoggedAndSkipped`, `TestReconcileFailsWhenNoPlannedTargetIsPresent`, `TestEmptyTargetSetRemovesEveryIPTargetAndSucceeds`, `TestA429OnATargetEndsTheReconcileWithThePauseInsteadOfSkippingIt`, `TestTemporaryErrorOnATargetEndsTheReconcileAfterTheRetriesInsteadOfSkippingIt`, `TestMissingTargetsRequeueWithinThirtySeconds`, `TestMissingTargetsThatStayMissingBackOffToTheResync`, `TestReleasedServiceStartsTheMissingTargetsBackOffOver`, `TestRefusedTargetsRaiseAWarningWhenTheyAppearAndWhenTheirCountChanges`, `TestResultCountsTheTargetsHetznerRefused`, `TestWarningsRepeatOncePerResyncWhileTheConditionLasts`, `TestWarningsAreNotRaisedOnBackoffStepsOrWatchEvents`, `TestReconcileThatIsNotSuccessfulRaisesNoWarningAndResetsNoWait`, `TestReconcileTheMemoSkipsStartsNoWaitOver`, `TestReleaseThatFailsAtHetznerStartsNoWaitOver`

### N-C1

Cordoned and NotReady nodes are not excluded from the targets.

Status: covered

Tests: `TestCordonedNodeIsAdmitted`, `TestNotReadyNodeIsAdmitted`, `TestNodeMarkedAsAutoscalerDeletionCandidateIsAdmitted`, `TestEveryModeKeepsCordonedAndNotReadyNodes`, `TestCordonedAndNotReadyNodesStayTargets`, `TestE2ECordonedNodeStaysATargetWhileAutoscalerTaintedNodeLeaves`

### N-C2

A node with the `node.kubernetes.io/exclude-from-external-load-balancers` label, a deletion timestamp, or the `ToBeDeletedByClusterAutoscaler` taint is never a target.

Status: covered

Tests: `TestNodeExcludedFromExternalLoadBalancersIsNotAdmittedWhateverTheLabelValue`, `TestNodeWithADeletionTimestampIsNotAdmitted`, `TestNodeTaintedForDeletionByTheClusterAutoscalerIsNotAdmittedWhateverTheEffect`, `TestNoModeTakesANodeThatIsNotAdmitted`, `TestExcludedDeletingAndAutoscalerTaintedNodesAreNotTargets`, `TestE2ECordonedNodeStaysATargetWhileAutoscalerTaintedNodeLeaves`

### N-C3

Server and label_selector targets of a balancer are never removed.

Status: covered

Tests: `TestServerAndLabelSelectorTargetsAreNeverRemoved`, `TestTypeDowngradeBelowTheServerAndLabelSelectorTargetsFailsWithHetznersErrorAndKeepsThem`

### N-C4

Under `Local`, a node is not a target when none of its endpoints is ready, or serving and terminating.

Status: covered

Tests: `TestSliceNodesTakesEndpointsThatAreReadyOrServingAndTerminating`, `TestLocalModeTakesTheAdmittedNodesThatHostEndpoints`, `TestLocalModeWithoutEndpointsTakesNoNode`, `TestLocalPolicyTargetsOnlyTheNodesOfTheServicesReadyEndpoints`

### N-C5

Past the limit, the set of targets is the same from one reconcile to the next, and the limit of the type is never exceeded, server and label selector targets included.

Status: covered

Tests: `TestTargetsPastTheLimitStayTheSameFromOneReconcileToTheNext`, `TestTargetsAreSortedDeduplicatedAndCutToTheLimitOfTheWantedType`, `TestPlanPastTheLimitKeepsTheSameTargetsFromOneCallToTheNext`, `TestPlanNeverExceedsTheLimit`, `TestPlanLeavesItsInputAsItIs`, `TestServerAndLabelSelectorTargetsCountAgainstTheLimit`, `TestTypeDowngradeLeavesRoomForServerAndLabelSelectorTargets`, `TestTargetsReachTheBalancerUnplannedPastTheLimitOfTheType`

## L. Balancer settings

### M-L1

Each TCP port becomes a balancer service forwarding to its nodePort, except port 80 while a redirect holds it (N-L11) and the ports the balancer type has no place for (N-L15). The health check follows the external traffic policy and the flags: `Local` checks the `healthCheckNodePort` over HTTP at `/healthz`, or the nodePort over TCP with `local-health-check=nodeport`; `Cluster` checks the nodePort over TCP, or port 10256 over HTTP at `/healthz` with `cluster-healthz`. PROXY protocol follows the annotation and the default. With PROXY protocol the status `ipMode` is `Proxy`, and the `robotlb/ip-mode` annotation overrides it. Two services on one listen port are rejected before any request. A health check interval annotation below the effective timeout, or a timeout annotation above the effective interval, is refused with its key, together with the service's other invalid settings; with both annotations set only the interval is refused, and the pair is not compared while either annotation is refused for its own value.

Status: covered

Tests: `TestMissingServicesAreAddedWithTheirHealthChecks`, `TestServiceOnAWantedPortThatDiffersIsUpdatedNeverDeletedOrAddedAgain`, `TestTwoServicesOnOneListenPortAreAnErrorBeforeAnyRequest`, `TestEachTCPPortBecomesAListenerForwardingToItsNodePort`, `TestHealthCheckFollowsTheTrafficPolicyAndTheFlags`, `TestHealthCheckTimingAppliesToEveryListener`, `TestHealthCheckIntervalAnnotationIsThreeToSixtySeconds`, `TestHealthCheckTimeoutAnnotationIsOneToSixtySeconds`, `TestHealthCheckTimingAnnotationsKeepIntervalAtLeastTimeout`, `TestHealthCheckRetriesAnnotationIsOneToFive`, `TestProxyModeAnnotationIsExactlyTrueOrFalse`, `TestProxyModeDefaultAppliesToEveryListener`, `TestIPModeAnnotationIsVIPOrProxyCaseSensitive`, `TestIPModeAnnotationWinsOverProxyProtocol`, `TestProxyProtocolWithoutIPModeAnnotationMeansProxyIPMode`, `TestWithoutProxyProtocolOrIPModeAnnotationTheConfiguredIPModeApplies`, `TestServiceWithoutAnnotationsTakesTheConfiguredDefaults`, `TestAnnotationsOverrideTheConfiguredDefaults`, `TestEveryInvalidAnnotationIsReported`, `TestListenersReachTheBalancerAsParsed`, `TestStatusIPModeIsProxyWithProxyProtocol`, `TestStatusIPModeAnnotationOverridesProxyProtocol`, `TestAddedServiceSendsHTTPCheckSettingsOnlyForAnHTTPCheckAndNoEmptyDomain`, `TestUpdatedServiceWithATCPCheckSendsNoHTTPCheckSettings`, `TestInvalidSettingsFailNamingTheServiceSettings`

### M-L2

Changes of algorithm and type are applied; the balancer is attached to or detached from a network according to `robotlb/lb-network` and `robotlb/lb-private-ip`; `robotlb/lb-network: ""` turns the default network off for the service. Algorithm, type, the network with the public interface, services and targets converge in that order. A network that does not exist or whose name several networks share is an error, and so is a private IP that does not parse or lies outside the network; a private IP without a network is ignored. Before a type that holds fewer targets than the balancer has, the IP targets that are not planned are removed. Before a type that holds fewer services than the balancer has, the services on ports that are not wanted are deleted, and when those that stay are still too many, the one on port 80 that gives way to a redirect (N-L11) is deleted too.

Status: covered

Tests: `TestAlgorithmAndTypeChangesAreApplied`, `TestBalancerIsAttachedToTheWantedNetworkWithTheRequestedIP`, `TestBalancerIsAttachedWithAnAddressHetznerPicksWhenNoIPIsRequested`, `TestBalancerIsDetachedFromEveryNetworkThatIsNotWanted`, `TestBalancerAttachedWithAnotherIPIsAttachedAgainOnceTheDetachFinished`, `TestNetworkThatIsMissingOrAmbiguousIsAnErrorNamingIt`, `TestPrivateIPWithoutANetworkIsIgnored`, `TestSettingsConvergeInTheOrderAlgorithmTypeNetworkServicesTargets`, `TestTypeDowngradeRemovesUnplannedIPTargetsFirstAndAddsMissingOnesAfter`, `TestPrivateIPThatIsNotAnAddressIsAnErrorBeforeAnyChange`, `TestAlgorithmAnnotationIsRoundRobinOrLeastConnections`, `TestLocationTypeAndBalancerNameAnnotationsAreTakenVerbatim`, `TestEmptyLocationTypeOrBalancerNameAnnotationIsRejected`, `TestNetworkAnnotationNamesThePrivateNetwork`, `TestConfiguredNetworkAppliesWithoutNetworkAnnotation`, `TestEmptyNetworkAnnotationTurnsTheConfiguredNetworkOff`, `TestPrivateIPAnnotationIsAnIPv4AddressInTheNetwork`, `TestPrivateIPAnnotationIsIgnoredWithoutANetwork`, `TestTypeDowngradeLeavesRoomForServerAndLabelSelectorTargets`, `TestPrivateIPOutsideTheNetworkIsAnErrorBeforeAnyChange`, `TestAlgorithmTypeLocationNetworkAndPrivateIPReachTheBalancer`, `TestEmptyNetworkAnnotationTurnsTheDefaultNetworkOff`, `TestNewPublicBalancerIsAttachedToItsNetworkAfterTheCreate`, `TestTypeThatHoldsFewerServicesIsSetAfterTheExtraOnesAreDeleted`, `TestTypeThatHoldsEveryServiceOfTheBalancerIsSetFirst`, `TestPort80GivesItsPlaceUpToASmallerTypeWhileTheRedirectWaits`

### M-L3

A Service annotated `robotlb/lb-public-interface: "false"` gets a balancer without a public interface, reachable only through its private network; its status carries the balancer's private IP; without a network the Service is rejected with an event.

Status: covered

Tests: `TestPublicInterfaceIsOnByDefault`, `TestPublicInterfaceCanBeTurnedOffInANetwork`, `TestTurningThePublicInterfaceOffWithoutANetworkIsRejected`, `TestPublicInterfaceAnnotationIsExactlyTrueOrFalse`, `TestFingerprintChangesWithTheRobotlbAnnotationsThatAffectAnExistingBalancer`, `TestPrivateBalancerIsCreatedInItsNetworkWithoutAPublicInterface`, `TestPrivateBalancerWithoutANetworkIsAnErrorBeforeAnyRequest`, `TestPublicInterfaceIsDisabledOnlyOnceTheNetworkIsAttached`, `TestPublicInterfaceIsEnabledBeforeTheLastNetworkIsDetached`, `TestPublicInterfaceComesBackWhenWantedWhileTheNetworkStays`, `TestPrivateBalancerMovingToAnotherAddressKeepsAnInterfaceThroughout`, `TestDetachingAnExtraNetworkLeavesAPrivateBalancerPrivate`, `TestPrivateBalancerThatAlreadyMatchesGetsNoMutatingCall`, `TestResultCarriesThePrivateIPHetznerPickedInTheWantedNetwork`, `TestFailedReconcileStillReportsThePrivateAddress`, `TestPrivateBalancerMovingToAnotherNetworkStaysPrivate`, `TestPrivateBalancerMovingToAnotherNetworkDetachesFirstWhenOnlyOneIsAllowed`, `TestFailedMoveLeavesThePrivateBalancerPrivateWhereItWas`, `TestTemporaryErrorOnTheNewNetworkStopsTheMoveBeforeTheOldNetworkGoes`, `TestBalancerHasAPublicInterfaceUnlessTheServiceTurnsItOff`, `TestStatusOfABalancerWithoutAPublicInterfaceCarriesItsPrivateAddressOnly`, `TestPrivateOnlyBalancerWithoutANetworkIsRejectedWithAnEvent`, `TestE2EServiceWithoutAPublicInterfaceGetsTheBalancersPrivateAddressInItsStatus`, `TestPrivateOnlyServicePublishesThePrivateAddress`

### M-L4

`robotlb/lb-protocol` is `tcp` (the default), `http` or `https` and applies to every listener. `robotlb/http-certificates` lists certificate IDs or names and `robotlb/http-managed-certificate-domains` lowercase DNS names, a leading `*.` allowed; both are comma-separated, spaces around an entry trimmed, and no entry empty. `robotlb/http-redirect-http` and `robotlb/http-sticky-sessions` are `true` or `false`, `robotlb/http-cookie-name` is an HTTP token of at most 100 characters and `robotlb/http-cookie-lifetime` a number of seconds from 30 to 86400. Without them a listener speaks TCP without certificates, redirect or sticky sessions. Each listener becomes a balancer service of that protocol: an `https` service terminates TLS with the certificates the service names by ID or name, and `http` and `https` services may use sticky sessions with a cookie name and lifetime. `robotlb/http-redirect-http: "true"` needs a TCP port 443 with a node port, refused together with the other invalid settings otherwise, and its listener alone carries the redirect; port 80 then serves plain `http`, without certificates, until the redirect takes it over, and every other port speaks `https` without a redirect. A setting left empty means the API's default, so a service that matches gets no call and one that differs in any setting is updated; while it waits for the managed certificate, M-L9 says what it takes. A certificate that does not exist is an error that names it, and one that several listeners name is looked up once. Settings of a listener or of its health check that the API refuses, its limits included, are rejected before any request. An annotation beyond the limits this item and M-L5 give is refused with its key, together with the service's other invalid settings.

Status: covered

Tests: `TestListenerProtocolAnnotationIsTCPHTTPOrHTTPS`, `TestCertificatesAnnotationListsIDsOrNamesSeparatedByCommas`, `TestManagedCertificateDomainsAreDNSNamesOrWildcards`, `TestRedirectHTTPAnnotationIsExactlyTrueOrFalse`, `TestStickySessionsAnnotationIsExactlyTrueOrFalse`, `TestCookieNameAnnotationIsAToken`, `TestServiceWithoutAnnotationsTakesTheConfiguredDefaults`, `TestEveryInvalidSettingIsReportedTogetherWithTheSourceRanges`, `TestHTTPSServiceIsAddedWithItsCertificatesRedirectAndStickySessions`, `TestHTTPSServiceThatMatchesWithTheAPIsDefaultsGetsNoCall`, `TestEveryHTTPSettingThatDiffersIsUpdatedNeverDeletedOrAddedAgain`, `TestCertificateThatDoesNotExistIsAnErrorNamingItBeforeAnyChange`, `TestSpecsAPIWouldRefuseAreRejectedBeforeAnyRequest`, `TestSpecsAtTheAPIsLimitsAreAccepted`, `TestCertificateNamedByEveryListenerIsLookedUpOnce`, `TestHTTPSettingsApplyToEveryListener`, `TestHTTPListenerTakesStickySessionsWithoutCertificates`, `TestTCPListenersCarryNoHTTPOptions`, `TestRedirectGoesOnPort443AndPort80ServesPlainHTTP`, `TestRedirectWithoutAPort443IsRefused`, `TestPort80ReachesTheSpecAsPlainHTTPNextToTheRedirectingListener`, `TestCookieLifetimeAnnotationIsSecondsWithinTheAPIsLimits`, `TestAnnotationsBeyondTheAPIsLimitsAreRefusedNamingTheKey`, `TestAnnotationsAtTheAPIsLimitsAreAccepted`, `TestHTTPSServiceTerminatesTLSWithAnUploadedCertificate`

### M-L5

`robotlb/lb-check-protocol` (`tcp`, `http` or `https`) replaces the automatic health check with one of each listener's node port over that protocol; it is how a service with PROXY protocol gets a TCP check. `robotlb/lb-check-path` starts with `/`, has no whitespace and at most 256 characters, by default `/`, `robotlb/lb-check-domain` is a lowercase DNS name of at most 128 characters, and `robotlb/lb-check-status-codes` lists at most 20 codes of three digits or `?` separated by commas. Without any `robotlb/lb-check-*` annotation the automatic check is unchanged. An HTTP health check sends the domain, accepts the status codes, by default `2??` and `3??`, and speaks TLS for `https`, which the API has as an HTTP check with TLS; a check that differs in any of them is updated. Other `robotlb/*` keys, `robotlb/lb-check-tls` among them, are ignored.

Status: covered

Tests: `TestCheckProtocolAnnotationIsTCPHTTPOrHTTPS`, `TestCheckPathAnnotationStartsWithASlash`, `TestCheckDomainAnnotationIsADNSName`, `TestCheckStatusCodesAreThreeDigitsOrQuestionMarks`, `TestAutomaticHealthCheckIsUnchangedWithoutCheckAnnotations`, `TestServiceWithoutAnnotationsTakesTheConfiguredDefaults`, `TestEveryInvalidSettingIsReportedTogetherWithTheSourceRanges`, `TestHTTPSServiceIsAddedWithItsCertificatesRedirectAndStickySessions`, `TestEveryHTTPSettingThatDiffersIsUpdatedNeverDeletedOrAddedAgain`, `TestHTTPSServiceThatMatchesWithTheAPIsDefaultsGetsNoCall`, `TestSpecsAPIWouldRefuseAreRejectedBeforeAnyRequest`, `TestSpecsAtTheAPIsLimitsAreAccepted`, `TestCheckOverrideAppliesToEveryListenerOnItsNodePort`, `TestAutomaticHTTPCheckKeepsHealthz`, `TestUnknownRobotlbAnnotationsAreIgnored`, `TestAnnotationsBeyondTheAPIsLimitsAreRefusedNamingTheKey`, `TestAnnotationsAtTheAPIsLimitsAreAccepted`

### M-L6

`robotlb/lb-primary-ipv4` and `robotlb/lb-primary-ipv6` name a Primary IP by its ID, a positive decimal, or by its name, which is not empty and has no spaces; a new balancer takes them. `robotlb/lb-ipv4-rdns` and `robotlb/lb-ipv6-rdns` are lowercase DNS names for the reverse DNS of the public addresses; without them the reverse DNS is left as it is. A Primary IP wanted on a balancer without a public interface is an error that names it. A new balancer refuses, with an error that names it, a Primary IP that does not exist, is assigned, is blocked, is of the other family, is bound to another location or network zone, or lies in a network zone where the network the service asks for has no subnet; that error names the network too. An existing or adopted balancer keeps its addresses, and the wanted Primary IPs it does not have, those that do not exist included, are named in a Warning event (M-K1). The reverse DNS of the public addresses, those of Primary IPs included, is set when it differs from the name; without a public interface it is not touched.

Status: covered

Tests: `TestPrimaryIPAnnotationsAreAnIDOrAName`, `TestRDNSAnnotationsAreDNSNames`, `TestServiceWithoutAnnotationsTakesTheConfiguredDefaults`, `TestEveryInvalidSettingIsReportedTogetherWithTheSourceRanges`, `TestBalancerIsCreatedOnThePrimaryIPsGivenByNameOrID`, `TestPrimaryIPThatCannotBeUsedIsAnErrorNamingItBeforeAnyChange`, `TestPrimaryIPOutsideTheZoneOfTheNetworkIsAnErrorBeforeAnyChange`, `TestExistingBalancerWithoutTheWantedPrimaryIPsIsReportedAndLeftAlone`, `TestExistingBalancerReportsAWantedPrimaryIPThatDoesNotExist`, `TestExistingBalancerOnTheWantedPrimaryIPsReportsNothing`, `TestReverseDNSOfThePublicAddressesIsSetOnce`, `TestEmptyReverseDNSLeavesItAsItIs`, `TestReverseDNSIsNotTouchedWithoutAPublicInterface`, `TestManagedDomainsPrimaryIPsAndReverseDNSReachTheBalancer`, `TestPrimaryIPsTheBalancerDoesNotHaveRaiseAWarningNamingThem`, `TestWarningsRepeatOncePerResyncWhileTheConditionLasts`, `TestWarningsAreNotRaisedOnBackoffStepsOrWatchEvents`, `TestNewBalancerTakesItsPrimaryIP`

### M-L7

`robotlb/lb-location` wins over the configured `default-lb-location`. A create request always names a location or a network zone. A new balancer is created in the location the service asks for; else at the location of its Primary IP; else in the network zone of the network it asks for, when every subnet of that network is in one zone; else in `hel1`. N-L14 may refuse that placement. An existing balancer is never moved.

Status: covered

Tests: `TestLocationTypeAndBalancerNameAnnotationsAreTakenVerbatim`, `TestBalancerIsCreatedInTheNetworkZoneWhenNoLocationIsGiven`, `TestLocationWinsOverTheNetworkZone`, `TestBalancerInANetworkZoneGoesToTheLocationOfItsPrimaryIP`, `TestBalancerWithoutLocationOrNetworkZoneGoesToTheLocationOfItsPrimaryIP`, `TestPlacementOfAnExistingBalancerIsNeverChanged`, `TestBalancerWithoutLocationZoneOrPrimaryIPGoesToTheZoneOfItsNetwork`, `TestBalancerWithNothingToPlaceItByGoesToHel1`, `TestNetworkWithoutOneZoneLeavesTheBalancerToHel1`, `TestEarlierPlacementWinsOverTheZoneOfTheNetwork`, `TestPlacementFallbackNeverMovesAnExistingBalancer`, `TestCreateRequestAlwaysNamesALocationOrANetworkZone`, `TestPrimaryIPInTheLocationOfTheSpecIsTakenWhateverTheNetworkZoneOfTheSpec`, `TestBalancerWithoutALocationLeavesThePlacementToTheHetznerLayer`

### M-L8

`spec.sessionAffinity: ClientIP` is accepted with a Warning event that names it (M-K1): Hetzner Cloud balancers have no client IP affinity.

Status: covered

Tests: `TestClientIPSessionAffinityIsAcceptedWithAWarning`, `TestClientIPSessionAffinityRaisesAWarning`, `TestWarningsRepeatOncePerResyncWhileTheConditionLasts`, `TestWarningsAreNotRaisedOnBackoffStepsOrWatchEvents`

### M-L9

An `https` service without certificates terminates TLS with the managed certificate for the service's domains. The certificate is labelled `robotlb/service-uid`, named after the balancer and its domains, and created when no managed certificate labelled for the service has those domains, in any order; the `https` services without certificates take it once it is issued. Until then a balancer service that already speaks HTTPS keeps its certificates and takes its other settings, any other is left as it is or not added yet, and the reconcile reports the certificate pending without failing; a failed issuance is reported with Hetzner's error and retried once per reconcile, never while an issuance runs. While the certificate is pending or failed, the memo skips no reconcile of the service, which is reconciled again after 30 seconds, then after waits that double, never longer than the resync interval. The controller keeps that wait only while it runs: a successful reconcile that finds the certificate issued or the service asking for no managed certificate, a release that completes, name-based cleanup (M-S4), a restart or a change of leader starts it over. A failure raises a Warning event with Hetzner's reason and the domains (M-K1): a failure for other domains is a new one, and a pending issuance after a failure ends nothing. A successful reconcile (M-K1) that finds the certificate for a set of domains, in any order, pending without a failure or refusal raises one Normal event `LoadBalancerCertificatePending` that names the domains, unless the successful reconcile before it found the certificate for those domains not issued too. The controller remembers what that reconcile found only while it runs and until a release of the service completes or the service is forgotten by name (M-S4), so after a restart, a change of leader, a completed release or name-based cleanup the next successful reconcile that finds those domains pending can announce them, also when they were announced or their issuance was found failed or refused before. When Hetzner refuses to create the certificate or to retry its issuance, that answer is reported the same way, and the rest of the balancer still converges. The same refusal gives the same reason: it carries nothing that changes from one answer to the next, such as Hetzner's correlation ID. Every reconcile lists the managed certificates labelled with the service and deletes those for domains the spec no longer asks for, all of them when it asks for none, once no service of the balancer uses them: a managed certificate for other domains is replaced, so the new one is created, the services move to it once it is issued, and then the old one is deleted. A release deletes the managed certificates labelled with the service that nobody else uses. A certificate in use elsewhere is kept as N-L12 says.

Status: covered

Tests: `TestManagedCertificateIsCreatedLabelledAndNamedAfterTheBalancer`, `TestManagedCertificateIsMatchedByItsDomainsInAnyOrder`, `TestManagedCertificateForOtherDomainsGetsANameOfItsOwn`, `TestReconcileListsTheServicesManagedCertificatesOnce`, `TestManagedCertificatesAreDeletedOnceTheSpecAsksForNoDomains`, `TestPendingManagedCertificateIsDeletedOnceTheSpecAsksForNoDomains`, `TestPendingManagedCertificateTheSpecAsksForIsKept`, `TestHTTPSServiceWithoutHTTPOptionsUsesTheManagedCertificate`, `TestIssuedManagedCertificateIsPutOnTheHTTPSServicesAndReused`, `TestManagedCertificateForOtherDomainsIsReplacedOnceTheNewOneIsIssued`, `TestHTTPSServiceWaitingForTheManagedCertificateKeepsItsCertificatesAndTakesItsOtherSettings`, `TestRedirectIsTurnedOnWithTheCurrentCertificatesWhileTheManagedOneIsPending`, `TestHTTPSServiceIsNeitherAddedNorConvertedBeforeTheManagedCertificateIsIssued`, `TestFailedIssuanceIsReportedWithoutFailingTheReconcile`, `TestFailedIssuanceIsRetriedOncePerReconcileAndNeverWhileItRuns`, `TestRefusedManagedCertificateRequestIsReportedAndStopsNothingElse`, `TestRefusedManagedCertificateGivesTheSameReasonEveryTime`, `TestReleaseDeletesOnlyTheManagedCertificatesLabelledWithTheService`, `TestReleaseFailsWhenTheManagedCertificatesCannotBeListed`, `TestReleaseFailsWhenAManagedCertificateCannotBeDeleted`, `TestHTTPSListenerWithManagedDomainsNamesNoCertificateOfItsOwn`, `TestPendingCertificateIsRetriedOnTheMissingTargetsCadenceWithoutTheMemo`, `TestFailedCertificateWarnsOnFirstFailureAndWhenTheReasonChanges`, `TestE2EManagedDomainsOnAnHTTPServiceAreRefusedWithoutACertificateRequest`, `TestRevertAfterAReconcileThatLeftTheCertificatePendingIsApplied`, `TestCertificateAndRefusedTargetsBackOffEachOnItsOwn`, `TestCertificateFailureForOtherDomainsWarnsAgain`, `TestPendingCertificateRaisesOneNormalEventPerDomains`, `TestWarningsRepeatOncePerResyncWhileTheConditionLasts`, `TestWarningsAreNotRaisedOnBackoffStepsOrWatchEvents`, `TestManagedCertificateIsTakenOnceIssuedAndItsWaitAnnounced`, `TestManagedDomainsInAnotherOrderAreTheSameCertificate`, `TestE2EPendingCertificateIsAnnouncedOnceInTheAPI`, `TestFailedCertificateIsNotWarnedAgainWhileItsRetriedIssuanceIsPending`, `TestReconcileThatIsNotSuccessfulRaisesNoWarningAndResetsNoWait`, `TestReleaseThatFailsAtHetznerStartsNoWaitOver`, `TestRefusalSeenOnlyByAFailedReconcileLeavesThePendingCertificateAnnouncedOnceAndCountedAsPending`, `TestFailedReconcilesNeitherAnnounceAPendingCertificateNorLetItBeAnnouncedTwice`, `TestCompletedReleaseForgetsTheCertificateFailure`, `TestReleasedServiceStartsTheCertificateWaitOver`, `TestRestartLetsAPendingCertificateBeAnnouncedAgainAlsoAfterAFailure`, `TestPendingCertificateIsAnnouncedAgainOnceItsDomainsChangedBack`, `TestPausesFailuresAndFailedReleasesKeepWhatTheControllerRemembers`

### N-L1

UDP and SCTP ports and ports without a nodePort get no balancer service; they get a `ports[].error` in the status and one event instead.

Status: covered

Tests: `TestPortsThatCannotBeExposedGetAPortErrorInsteadOfAListener`, `TestServiceWithoutAnExposablePortHasNoListener`, `TestPortsThatCannotBeExposedGetAnErrorInTheStatusAndOneEvent`

### N-L2

A balancer service on a port that is still wanted is never deleted, and no service is deleted and added again where an update does. A port the balancer type has no place for (N-L15) is not wanted. The one exception is port 80: a listener of the spec there gives way to the redirect once the redirect can be turned on (N-L11), or earlier when a smaller type needs its place (M-L2).

Status: covered

Tests: `TestServiceOnAWantedPortThatDiffersIsUpdatedNeverDeletedOrAddedAgain`, `TestServicesOnUnwantedPortsAreDeleted`, `TestEveryHTTPSettingThatDiffersIsUpdatedNeverDeletedOrAddedAgain`, `TestPort80GivesItsPlaceUpToASmallerTypeWhileTheRedirectWaits`

### N-L3

A wanted network attached with a matching IP is never detached.

Status: covered

Tests: `TestWantedNetworkAttachedWithTheRequestedIPIsNeverDetached`, `TestBalancerIsDetachedFromEveryNetworkThatIsNotWanted`

### N-L4

A balancer that already matches gets no mutating call.

Status: covered

Tests: `TestBalancerThatAlreadyMatchesGetsNoMutatingCall`, `TestBalancerLabelledWithTheServiceUIDIsUsedWhateverItsName`, `TestWantedNetworkAttachedWithTheRequestedIPIsNeverDetached`, `TestPrivateIPWithoutANetworkIsIgnored`, `TestTargetsPastTheLimitStayTheSameFromOneReconcileToTheNext`, `TestPrivateBalancerThatAlreadyMatchesGetsNoMutatingCall`

### N-L5

A service without a port that can be exposed does not get a new balancer, and an existing balancer and the status are left as they are.

Status: covered

Tests: `TestServiceWithoutExposablePortsGetsNoBalancerAndKeepsItsStatus`

### N-L6

A balancer is never left without any interface: its public interface goes off only while it is attached to a network and comes on before its last network is detached, and a private balancer that keeps a network never has its public interface turned on.

Status: covered

Tests: `TestPublicInterfaceStaysOnWhileTheWantedNetworkCannotBeAttached`, `TestPublicInterfaceIsDisabledOnlyOnceTheNetworkIsAttached`, `TestPublicInterfaceIsEnabledBeforeTheLastNetworkIsDetached`, `TestPrivateBalancerMovingToAnotherAddressKeepsAnInterfaceThroughout`, `TestDetachingAnExtraNetworkLeavesAPrivateBalancerPrivate`, `TestPrivateBalancerMovingToAnotherNetworkStaysPrivate`, `TestTemporaryErrorOnTheNewNetworkStopsTheMoveBeforeTheOldNetworkGoes`

### N-L7

HTTP settings without what they need are rejected whenever they are present, `false` included: `https` without exactly one of `robotlb/http-certificates` and `robotlb/http-managed-certificate-domains`, either of them without `https`, `robotlb/http-redirect-http` without `https`, `robotlb/http-sticky-sessions` without `http` or `https`, and `robotlb/http-cookie-name` or `robotlb/http-cookie-lifetime` without `robotlb/http-sticky-sessions: "true"`. A setting is rejected at most once: not again for what it lacks when its own value is rejected, and not for an annotation it depends on that is itself rejected.

Status: covered

Tests: `TestHTTPSWithoutACertificateIsRejected`, `TestHTTPSWithBothCertificatesAndManagedDomainsIsRejected`, `TestCertificatesWithoutHTTPSAreRejected`, `TestRedirectHTTPWithoutHTTPSIsRejected`, `TestStickySessionsWithoutHTTPOrHTTPSAreRejected`, `TestCookieSettingsWithoutStickySessionsAreRejected`, `TestSettingsThatDependOnAnInvalidAnnotationAreNotRejectedAgain`, `TestSettingRejectedForItsValueIsNotRejectedAgainForWhatItLacks`, `TestInvalidAnnotationsRaiseAnEventNamingTheKeysAndCallNoHetzner`

### N-L8

`robotlb/lb-check-path`, `robotlb/lb-check-domain` and `robotlb/lb-check-status-codes` are rejected unless `robotlb/lb-check-protocol` is `http` or `https`, an automatic HTTP check keeping `/healthz`; each is rejected whenever it is present, and at most once, as in N-L7.

Status: covered

Tests: `TestCheckPathDomainAndStatusCodesWithoutAnHTTPCheckAreRejected`, `TestSettingsThatDependOnAnInvalidAnnotationAreNotRejectedAgain`, `TestSettingRejectedForItsValueIsNotRejectedAgainForWhatItLacks`, `TestInvalidAnnotationsRaiseAnEventNamingTheKeysAndCallNoHetzner`, `TestCheckSettingsNeedAnExplicitCheckProtocol`

### N-L9

A service with `spec.loadBalancerSourceRanges`, or with a non-empty `service.beta.kubernetes.io/load-balancer-source-ranges` annotation, the older form of the field, is rejected together with its other invalid settings. Hetzner Cloud firewalls do not apply to load balancers, so the ranges could not be enforced. Any ranges are refused, an allow-all `0.0.0.0/0` included; removing them serves the service again. The error names the field or the annotation and the ranges, and is marked as unsupported. An empty annotation, or one of whitespace only, is ignored. A service that already has a balancer and gains ranges keeps it: the Warning event says the balancer ignores the ranges and is no longer updated until they are removed.

Status: covered

Tests: `TestLoadBalancerSourceRangesAreRefusedAsUnenforceable`, `TestSourceRangesAnnotationIsRefusedLikeTheSpecField`, `TestEveryInvalidSettingIsReportedTogetherWithTheSourceRanges`, `TestInvalidAnnotationsRaiseAnEventNamingTheKeysAndCallNoHetzner`, `TestServedServiceThatGainsSourceRangesKeepsItsBalancerAndIsToldSo`, `TestNewServiceWithSourceRangesIsNeverToldOfABalancerItDoesNotHave`, `TestServiceWithSourceRangesIsRefusedAndAServedOneKeepsItsBalancer`

### N-L10

No request changes, unassigns or deletes a Primary IP. A Primary IP changes only through its balancer: a new balancer takes it (M-L6), the reverse DNS of its address is set when the service names one (M-L6), and when the balancer is deleted its own `auto_delete`, which the controller never sets, decides whether it is deleted or stays unassigned.

Status: covered

Tests: `TestPrimaryIPsAreNeverChangedOrDeleted`

### N-L11

While a service of the balancer redirects HTTP to HTTPS, port 80, which the redirect holds, is never deleted as an unwanted service, and a listener of the spec on port 80 is not added there again. A service that redirects and itself listens on port 80 is rejected before any request. A listener of the spec on port 80 next to the redirect serves the port with its current node port until the redirect can be turned on: a service that already speaks HTTPS turns it on with the certificates it has, and one that has none yet waits for the managed certificate (M-L9); then the service on port 80 is deleted and the redirect turned on. While the redirect waits, a service on port 80 is not added to a balancer that is full, and gives its place up to a smaller type (N-L15, M-L2). Without a listener on port 80 in the spec, the service on port 80 is deleted at once, even while the redirect waits: the node port it sends to is no longer the service's, and Kubernetes may give it to another one. A redirect that moves is turned off before a redirect is turned on.

Status: covered

Tests: `TestPort80OfARedirectToHTTPSIsNeverDeleted`, `TestRedirectIsTurnedOnWithTheCurrentCertificatesWhileTheManagedOneIsPending`, `TestTurningARedirectOnDeletesTheServiceOnPort80First`, `TestMovingTheRedirectTurnsItOffBeforeItIsTurnedOn`, `TestRedirectNextToAListenerOnPort80IsAccepted`, `TestPort80ListenerOfTheSpecServesItsCurrentNodePortWhileTheRedirectWaits`, `TestPort80WithoutAListenerInTheSpecIsDeletedAtOnceWhileTheRedirectWaits`, `TestRedirectingServiceThatListensOnPort80ItselfIsRejected`, `TestPort80ListenerIsNotAddedAgainWhileTheRedirectHoldsThePort`, `TestPort80ListenerServesThePortOnceTheOldRedirectGoesWhileTheNewOneWaits`, `TestPort80ListenerNextToAnHTTPSServiceThatDoesNotRedirectIsKept`, `TestRedirectOnTheCurrentCertificatesTakesPort80WhileTheNewManagedOneIsIssued`, `TestPort80IsNotAddedToAFullBalancerWhileTheRedirectWaits`, `TestPort80GivesItsPlaceUpToASmallerTypeWhileTheRedirectWaits`

### N-L12

Only managed certificates labelled with the service's UID are ever deleted, and none while a balancer of the service still uses it, the services this reconcile adds or updates included. A release deletes them only once every balancer labelled with that UID is gone: when a balancer cannot be deleted, it keeps them and fails, so that the next release retries both. A managed certificate that another balancer uses is not deleted, and neither it nor one that Hetzner refuses to delete as `resource_in_use` fails a reconcile or a release: the result names it with the users Hetzner lists, and a successful reconcile, or a release whose Hetzner calls end without an error, gives the service a Warning event `LoadBalancerCertificateInUse` that names them too (M-K1); a release that keeps one still removes the finalizer. A later reconcile deletes it once it is free, unless the service asks for its domains again and takes it back. A release leaves it in the project, and its event says to delete it by hand if no one needs it.

Status: covered

Tests: `TestReleaseDeletesOnlyTheManagedCertificatesLabelledWithTheService`, `TestReleaseDeletesTheManagedCertificatesOnlyOnceEveryBalancerOfTheServiceIsGone`, `TestManagedCertificateForOtherDomainsIsReplacedOnceTheNewOneIsIssued`, `TestManagedCertificateAListenerOfTheServiceStillNamesIsKept`, `TestManagedCertificateAListenerTakesInTheSameReconcileIsKept`, `TestSupersededManagedCertificateAnotherBalancerUsesIsKeptUntilItIsFree`, `TestSupersededManagedCertificateHetznerReportsInUseIsKeptAndRetriedLater`, `TestReleaseKeepsAManagedCertificateAnotherBalancerUsesAndSucceeds`, `TestReleaseKeepsAManagedCertificateHetznerReportsInUseAndSucceeds`, `TestReleaseWaitsForTheBalancersToGoBeforeItListsTheCertificates`, `TestReleaseThatCannotListTheBalancersFailsAndKeepsTheCertificates`, `TestCertificatesInUseRaiseAWarningNamingThemAndTheirUsers`, `TestWarningsRepeatOncePerResyncWhileTheConditionLasts`, `TestWarningsAreNotRaisedOnBackoffStepsOrWatchEvents`, `TestCertificatesInUseOfARetriedReleaseWarnOnce`, `TestReleaseThatFailsAtHetznerRaisesNoCertificateInUseWarning`

### N-L13

No balancer is created, adopted or changed before the network and the private IP the service asks for are known to be usable and its certificates are known to exist, and no balancer is created before its Primary IPs are known to exist and to be usable for it. A failing later step still reports the balancer, so that its address can be published.

Status: covered

Tests: `TestNetworkOrPrivateIPThatCannotBeUsedMakesNoChangeBeforeTheBalancerExists`, `TestPrimaryIPThatCannotBeUsedIsAnErrorNamingItBeforeAnyChange`, `TestPrimaryIPOutsideTheZoneOfTheNetworkIsAnErrorBeforeAnyChange`, `TestCertificateThatDoesNotExistIsAnErrorNamingItBeforeAnyChange`, `TestLookupThatFailsMakesNoChange`, `TestResultCarriesTheBalancerWhenALaterStepFails`

### N-L14

No balancer is created in a network zone where the network the service joins has no subnet. Before a create, the zone of the placement, whatever chose it (the location, the network zone, the Primary IP's location, the zone of the network or the `hel1` fallback), is checked against the zones of the network's subnets. When it is not among them, the create is refused before any mutating request, and the error names the network, its zones and `robotlb/lb-location`; a Primary IP outside them is refused as M-L6 says. When the service joins a network, a location that does not exist is refused the same way, with an error that names it. The location is looked up for this check only. An existing balancer is never moved and never refused for it.

Status: covered

Tests: `TestCreateWhosePlacementIsOutsideTheZonesOfItsNetworkIsRefusedBeforeAnyChange`, `TestExistingBalancerOutsideTheZonesOfItsNetworkIsNeitherMovedNorRefused`, `TestLocationIsLookedUpOnlyToCreateABalancerInANetwork`, `TestLocationLookupThatFailsMakesNoChange`, `TestEarlierPlacementWinsOverTheZoneOfTheNetwork`, `TestPrimaryIPOutsideTheZoneOfTheNetworkIsAnErrorBeforeAnyChange`

### N-L15

A balancer is never given more services than the type the service asks for holds, whatever type it has. The ports that get a place are the first in the order of the spec, except that a listener that redirects HTTP to HTTPS always has one. The ports N-L1 leaves out take no place, and neither does port 80 next to such a listener, since it gives way to the redirect (N-L11); while the redirect waits for the managed certificate, port 80 is added after the other ports, and only if the balancer has a place left. Each port without a place gets `robotlb.aenix.io/BalancerTypeLimitExceeded` in its `ports[].error` in the status; a reconcile that fails does not clear it, since it may not have added the port. The Warning event `LoadBalancerPortsNotExposed` (N-L1) then also gives the number of ports that need a place, the type and its limit, and says to use fewer ports or a larger type through `robotlb/balancer-type` or `--default-lb-type`. The rest of the reconcile goes on as without such ports: the balancer gets its other services, its targets and its settings, and its address is published.

Status: covered

Tests: `TestServicesPastTheLimitOfTheTypeAreLeftOutInTheOrderOfTheSpec`, `TestHetznerIsNeverAskedForAServicePastTheLimit`, `TestAsManyServicesAsTheTypeHoldsLeaveNoneOut`, `TestServiceLimitIsTheOneOfTheWantedTypeNotOfTheCurrentOne`, `TestPort80NextToARedirectTakesNoPlaceInTheServiceLimit`, `TestRedirectKeepsItsPlaceWhateverItsOrder`, `TestPort80IsNotAddedToAFullBalancerWhileTheRedirectWaits`, `TestPort80TakesOnlyAPlaceLeftOverWhileTheRedirectWaits`, `TestPort80GetsTheLastPlaceOfABalancer`, `TestPortsLeftOutAreReportedWhenALaterStepFails`, `TestPortsPastTheLimitOfTheTypeGetAnErrorInTheStatusAndOneEvent`, `TestFailedReconcileStillNamesThePortsPastTheLimitInTheStatus`, `TestFailedReconcileKeepsTheLimitErrorOfAPortUntilOneSucceeds`, `TestE2ERefusedTypeChangeKeepsTheLimitErrorOfAPort`, `TestFailedReconcileGivesNoLimitErrorToAPortThatHadAnother`, `TestE2EServiceWithMorePortsThanItsTypeHoldsGetsABalancerWithTheFirstOnes`, `TestE2EPortsThatCannotBeExposedTakeNoPlaceInTheServiceLimit`

## H. Hetzner API budget and errors

### M-H1

Until its record expires, a reconcile whose fingerprint is unchanged makes no request: the record lasts the resync interval, or only until the retry M-C4 asks for while targets are missing, and a reconcile that leaves the managed certificate pending records nothing (M-L9); after a reconcile that fails after reading the service, or once the resync interval has passed, the memo does not skip. `locked`, `conflict`, `robot_unavailable` and 5xx answers are retried at most twice, after 1s and 2s. A 429 closes the gate, the pause follows the rate limit headers, and services are spread over it; a service that hit the rate limit is requeued after its share of the pause without an error, so its failure backoff does not grow. When the status write after a 429 also gets a conflict, the pause still wins over the conflict retry and the `SyncLoadBalancerFailed` event is raised. The pause waits for 60 requests of the hourly budget, between 10 seconds and 16 minutes; without usable headers it starts at a minute and doubles per consecutive closure up to 16 minutes. A request that gets no answer gives up after 30 seconds.

Status: covered

Tests: `TestTemporaryErrorsAreRetriedTwiceAfterOneAndTwoSeconds`, `TestTemporaryErrorIsGivenUpAfterTwoRetries`, `TestCreateLabelUpdateAndDeleteAreRetriedOnTemporaryErrors`, `TestA429AbortsTheReconcileAtOnceWithThePauseOfTheRateLimit`, `TestGateClosesOnA429AndFailsLaterRequestsWithoutSendingThem`, `TestGateOpensAgainOnceThePauseHasPassed`, `TestPauseWaitsForSixtyRequestsOfTheHourlyBudget`, `TestPauseStaysBetweenTenSecondsAndSixteenMinutes`, `TestPauseWithoutUsableHeadersStartsAtAMinuteAndDoublesPerClosureUpToSixteenMinutes`, `TestFallbackPauseStartsShortAgainAfterAQuietPeriodAsLongAsTheLastPause`, `TestFallbackPauseKeepsDoublingWithinAQuietPeriodShorterThanTheLastPause`, `TestA429ThatArrivesWhileTheGateIsClosedDoesNotLengthenThePause`, `TestSpreadAddsADeterministicDelayBelowAQuarterOfTheWait`, `TestActionPollsAreRetriedOnTemporaryErrors`, `TestServerErrorsWithoutAJSONBodyAreRetriedToo`, `TestUnknownServiceIsNotSkipped`, `TestUnchangedServiceIsSkippedUntilItsRecordExpires`, `TestChangedFingerprintIsNotSkipped`, `TestForgottenServiceIsNotSkipped`, `TestRecordReplacesTheEarlierRecordOfTheService`, `TestRecordsOfServicesAreSeparate`, `TestMemoIsSafeForConcurrentUse`, `TestFingerprintOfTheSameInputsIsTheSame`, `TestFingerprintIgnoresTheOrderOfTargets`, `TestFingerprintLeavesTheTargetsAsTheyAre`, `TestFingerprintChangesWithTheSpec`, `TestFingerprintChangesWithTheRobotlbAnnotationsThatAffectAnExistingBalancer`, `TestFingerprintIgnoresTheBalancerNameAndLocationAnnotations`, `TestFingerprintIgnoresStatusAndOtherMetadata`, `TestFingerprintChangesWithTheTargets`, `TestFingerprintChangesWithTheListeners`, `TestFingerprintPanicsInsteadOfGivingAServiceItCannotEncodeASharedDigest`, `TestUnchangedServiceWithinTheResyncMakesNoRequestAndNoWrite`, `TestServiceIsReconciledAgainOnceTheResyncPassed`, `TestChangedServiceIsReconciledWithinTheResync`, `TestRateLimitedReconcileRequeuesAfterTheSpreadPauseWithoutAnError`, `TestRateLimitPauseWinsOverAStatusWriteConflict`, `TestE2EReconcileWithNothingChangedMakesNoRequest`, `TestE2EClosedRateLimitGateLetsNoRequestThrough`, `TestRateLimitedReconcileDropsTheMemoSoThatARevertIsApplied`, `TestSuccessRequeuesAfterTheResync`, `TestFingerprintIsTheSameOnEveryCallWhateverTheOrderOfMaps`, `TestFingerprintTreatsNilAndEmptyListsAlike`, `TestFingerprintTellsATargetPortNumberFromANameAndFromItsText`, `TestFingerprintOfAnAnnotationThatIsNotValidUTF8DoesNotPanic`, `TestReleaseStopsAtTheRateLimitWithoutTryingTheOtherBalancers`, `TestRequestTimeoutIsThirtySecondsByDefault`, `TestAnswerThatNeverComesFailsTheRequestAtTheTimeout`, `TestFailedReconcileDropsTheMemoSoThatARevertIsApplied`, `TestMissingTargetsRequeueWithinThirtySeconds`, `TestReconcileWhoseStatusWriteGetsAConflictDropsTheMemoSoThatARevertIsApplied`

### M-H2

The Hetzner client exports on the metrics registry it is given the rate limit of the latest answer that reports it, `robotlb_hetzner_ratelimit_limit` and `robotlb_hetzner_ratelimit_remaining`; whether the gate is closed, `robotlb_hetzner_ratelimit_gate_closed` as 1 or 0; the pause left, `robotlb_hetzner_ratelimit_pause_seconds`; and the 429 answers, `robotlb_hetzner_ratelimit_exceeded_total`, which the requests the gate holds back do not count in. An answer without the rate limit headers leaves the last values. When the registry already holds these metrics the client logs it and works without them, and the registry keeps exporting those of the client that registered them first.

Status: covered

Tests: `TestGateExportsTheLimitAndRemainingRequestsOfTheLatestAnswer`, `TestGateExportsWhetherItIsClosedAndThePauseLeft`, `TestGateCountsEvery429ButNoRequestItHoldsBack`, `TestClientExportsTheRateLimitMetricsInItsMetricsRegistry`, `TestDuplicateMetricsRegistrationIsLoggedAndTheClientStillWorks`, `TestMetricsServeTheServiceGaugesAndTheRateLimit`

### N-H1

While the gate is closed no request reaches Hetzner, hcloud-go's own retries included.

Status: covered

Tests: `TestHCloudRetriesSendNothingWhileTheGateIsClosed`, `TestGateClosesOnA429AndFailsLaterRequestsWithoutSendingThem`, `TestNoRequestReachesHetznerWhileTheRateLimitPauseLasts`

### N-H2

Permanent 4xx answers (`invalid_input`, `protected`, 404) are not retried within a reconcile.

Status: covered

Tests: `TestPermanentErrorsAreNotRetried`, `TestClientErrorsWithoutAJSONBodyAreNotRetried`, `TestCreateWhoseActionPollIsRefusedIsAnErrorAndGoesNoFurther`

### N-H3

The pause is not the time until `RateLimit-Reset`.

Status: covered

Tests: `TestPauseIsNotTheTimeUntilRateLimitReset`

### N-H4

A service with a broken configuration does not spin in a hot loop: it backs off from 5s to 300s, and gets no more events than attempts.

Status: covered

Tests: `TestFailuresBackOffFromFiveSecondsToFiveMinutes`, `TestEveryFailedAttemptRaisesExactlyOneEvent`, `TestHetznerFailureWithStatusConflictRaisesEventAndReturnsError`

### N-H5

A Hetzner token never appears literally in the controller's three outputs, its log lines, its events and its error texts: it is replaced wherever it occurs, inside a longer word too. Every log line is redacted as it is written: the controller's own records, the lines of klog, which client-go logs through, and those of the standard `log` package. A token shorter than 16 characters, which could match the syntax a log handler writes around it, keeps the controller from starting (N-P1).

Limits: the token never appears literally in a log line as written; a value the handler encodes, such as base64 of bytes in JSON, keeps that encoding. A Go runtime panic and the error the process exits with go to standard error outside the logger and are not redacted.

Status: covered

Tests: `TestHCloudTokenIsNotInConfigurationErrors`, `TestHCloudTokenIsNotInFormattedOrLoggedConfiguration`, `TestStartupLogNamesTheVersionAndHidesTheHCloudToken`, `TestHetznerTokenIsNeverInErrorsOrLogs`, `TestTokenNeverAppearsInEventsLogsOrReturnedErrors`, `TestHCloudTokenShorterThanSixteenCharactersIsRejectedWithoutShowingIt`, `TestWithoutATokenNothingIsRedacted`, `TestTokenOfSixteenCharactersOrMoreIsRedactedWhereverItOccurs`, `TestTokenInTheNoteOfALastingWarningIsRedacted`, `TestEveryLogRecordHasTheTokenRedacted`, `TestKlogAndStandardLogLinesHaveTheTokenRedacted`, `TestControllerRuntimeLinesHaveTheTokenRedacted`

### N-H6

A node heartbeat, or an EndpointSlice rebuilt on the same nodes, causes no reconcile that makes Hetzner requests.

Status: covered

Tests: `TestNodeChangeOfLabelsAddressesDeletionOrAutoscalerTaintIsReported`, `TestNodeReadinessCordoningAndHeartbeatsAreNotAChange`, `TestSliceRebuiltOnTheSameNodesIsNotAChange`, `TestSliceGainingOrLosingANodeIsAChange`, `TestNodeHeartbeatReadinessAndCordoningEnqueueNothing`, `TestEndpointSliceChurnOnTheSameNodesEnqueuesNothing`, `TestNodeChangesThatMoveTargetsEnqueue`, `TestEndpointSliceChangesOfTheNodeSetEnqueue`, `TestE2ENodeHeartbeatReadinessAndCordoningMakeNoRequest`, `TestE2EEndpointSliceChurnOnTheSameNodesMakesNoRequest`

## K. Kubernetes writes

### M-K1

The finalizer is added before the first mutating Hetzner call. The status carries the IPv4 address, and the IPv6 address with `ipv6-ingress`, with `ipMode`; it is written also when a reconcile fails after its balancer exists, unless the failure leaves no address to publish. On release the status loses the entries of the service's balancers as M-S2 says. A Warning event about a condition that lasts, as refused targets (M-C4), targets left out (M-C3), Primary IPs not applied (M-L6), an ignored setting (M-L8), a managed certificate that cannot be issued (M-L9) and managed certificates in use (N-L12) are, is raised when a successful reconcile, or a release whose Hetzner calls end without an error, first finds the condition or finds its note changed, then at most once per resync interval while it lasts, and never on the reconciles in between: neither on the retries of a backoff nor on those a watch event starts. A successful reconcile, here and in M-C4, M-L9 and N-L12, is one that gets as far as its Hetzner calls, neither skipped by the memo nor stopped by the pause, and whose Hetzner calls and status write end without an error. Once the interval has passed, the first successful reconcile (M-H1) raises it again, except that the Warning of a failed managed certificate whose retried issuance is pending is raised again only by a reconcile that finds it failed. A release raises `LoadBalancerCertificateInUse` before it removes the finalizer, so when its finalizer patch fails, the Warning has already been raised. The interval is measured between the starts of the reconciles that raise the Warning, so a reconcile that runs long can put two of them closer together in wall-clock time. The controller remembers its Warnings only while it runs and until a release of the service completes or the service is forgotten by name (M-S4), so after a restart, a change of leader, a completed release or name-based cleanup a lasting one can be raised again before its interval has passed. Events go to the core `v1` Events API from the component `robotlb`: a repeated note is counted on its event, and a different note becomes an event of its own until ten different notes of one reason follow each other within ten minutes; from then on client-go combines them on one event whose message is the latest note behind the prefix `(combined from similar events):`. Each reason of a service has its own share of the rate limit client-go puts on the events about one object. A reconcile or release that fails after reading the service raises a Warning event `SyncLoadBalancerFailed`, unless its only failure is a write that lost its optimistic lock or a status write conflict; when M-H1's rate-limit pause applies, the event is still raised. Outside the rate-limit case, a status write conflict joined with another reconcile failure suppresses neither that event nor the returned error, which the workqueue backs off as N-H4 says. A status write conflict that is the reconcile's only failure, and a conflict on the status clear or on the finalizer removal that is a release's only failure, are retried after one second, then after waits that double on each such conflict up to five minutes; a 409 during a rate-limited reconcile or joined with another failure does not grow this wait. The controller keeps that wait only while it runs: a successful reconcile, a release that completes, name-based cleanup (M-S4), a restart or a change of leader starts it over. A conflict on adding the finalizer, which comes before any Hetzner request, is retried after one second when it is the only failure. The note the controller gives every event is at most 1024 bytes, before client-go adds that prefix.

Status: covered

Tests: `TestFinalizerIsAddedBeforeTheFirstHetznerCall`, `TestStatusCarriesTheBalancerIPv4WithItsIPModeAndPorts`, `TestStatusCarriesTheIPv6AddressToo`, `TestServiceWithoutClassIsReleasedAndItsStatusClearedWhenUnclassedServicesStopBeingHandled`, `TestDeletedServiceIsReleasedAndItsStatusLeftAlone`, `TestServiceThatStopsBeingALoadBalancerIsReleasedAndItsStatusLeftAlone`, `TestFailureRaisesSyncLoadBalancerFailedWithANoteOfAtMost1024Bytes`, `TestE2EServiceGetsABalancerTheFinalizerAndAStatus`, `TestPortsEventNoteIsCutToAtMost1024BytesOfValidUTF8`, `TestInvalidAnnotationsRaiseAnEventNamingTheKeysAndCallNoHetzner`, `TestFailedReconcileStillPublishesTheBalancerItReached`, `TestFailedReconcileWithoutABalancerWritesNoStatus`, `TestFailedReconcileThatYieldsNoAddressKeepsThePublishedOne`, `TestReleaseClearsOnlyTheIngressEntriesOfTheServicesBalancers`, `TestReleaseOfAServiceOfAnotherClassKeepsOtherControllersIngress`, `TestFailedStatusClearDeletesNothingAndTheRetryClearsIt`, `TestWarningsRepeatOncePerResyncWhileTheConditionLasts`, `TestWarningsAreNotRaisedOnBackoffStepsOrWatchEvents`, `TestFailedStatusWriteOnAFailedReconcileIsNamedInTheEvent`, `TestCertificatesInUseOfARetriedReleaseWarnOnce`, `TestE2EChangedNoteOfALastingWarningReachesTheAPI`, `TestEveryReasonOfAServiceHasItsOwnShareOfTheEventRateLimit`, `TestServiceWithSourceRangesIsRefusedAndAServedOneKeepsItsBalancer`, `TestEventRecorderWritesNothingOnceStopped`, `TestFailedCertificateWarnsOnFirstFailureAndWhenTheReasonChanges`, `TestFailedCertificateIsNotWarnedAgainWhileItsRetriedIssuanceIsPending`, `TestReconcileThatIsNotSuccessfulRaisesNoWarningAndResetsNoWait`, `TestReleaseThatFailsAtHetznerRaisesNoCertificateInUseWarning`, `TestWarningIntervalCountsFromTheStartOfTheReconcileThatRaisedIt`, `TestFinalizerWritesUseTheOptimisticLock`, `TestCompletedReleaseLetsALastingWarningBeRaisedAgainWithinItsInterval`, `TestReleaseThatFailsKeepsTheFinalizerAndRaisesAnEvent`, `TestRestartLetsALastingWarningBeRaisedAgainWithinItsInterval`, `TestPausesFailuresAndFailedReleasesKeepWhatTheControllerRemembers`, `TestRateLimitedReconcileRequeuesAfterTheSpreadPauseWithoutAnError`, `TestRateLimitPauseWinsOverAStatusWriteConflict`, `TestSingleStatusWriteConflictRaisesNoSyncFailureEvent`, `TestPersistentStatusWriteConflictsBackOffAndBoundHetznerCalls`, `TestHetznerFailureWithStatusConflictRaisesEventAndReturnsError`, `TestJoinedFailureDoesNotGrowStatusConflictBackoff`, `TestSuccessfulReconcileResetsStatusConflictBackoff`, `TestRestartStartsStatusConflictBackoffOver`, `TestStatusConflictBackoffSurvivesOtherFailures`, `TestReleaseStatusConflictsBackOff`, `TestReleaseFinalizerConflictsBackOff`, `TestCompletedReleaseStartsTheConflictBackoffOver`

### N-K1

Finalizers of others are never removed or reordered; concurrent writes are checked through conflicts.

Status: covered

Tests: `TestDeletedServiceIsReleasedAndLosesOnlyOurFinalizer`, `TestFinalizerIsAddedBeforeTheFirstHetznerCall`, `TestFinalizerWritesUseTheOptimisticLock`, `TestE2EOtherFinalizerSurvivesAddingAndRemovingOurs`

### N-K2

An unchanged status is not written again.

Status: covered

Tests: `TestUnchangedStatusIsNotWrittenAgain`, `TestUnchangedServiceWithinTheResyncMakesNoRequestAndNoWrite`

### N-K3

An entry the controller publishes in the status holds no unknown field and never a target address. When the service asks for a public interface, the controller publishes no private address. When it asks for none and its balancer has no public interface, the only address the controller publishes is the balancer's private IPv4.

Status: covered

Tests: `TestStatusOfABalancerWithAPublicInterfaceHoldsNoUnknownFieldAndNoTargetOrPrivateAddress`, `TestServiceThatAsksForAPublicInterfaceGetsNoPrivateAddressPublished`, `TestStatusOfABalancerWithoutAPublicInterfaceCarriesItsPrivateAddressOnly`, `TestE2EServiceWithoutAPublicInterfaceGetsTheBalancersPrivateAddressInItsStatus`

### N-K4

The Hetzner calls of one reconcile or release run under a five minute deadline, so a call that hangs fails the reconcile instead of holding a worker. The status writes around them are outside that deadline: a reconcile that runs out of time still publishes a balancer it reached that already has the address the service's setting asks for (M-K1).

Status: covered

Tests: `TestReconcileAndReleaseRunUnderAFiveMinuteDeadline`, `TestReconcileThatRunsOutOfTimeStillPublishesTheBalancerItReached`

## P. Process

### M-P1

The 15 `ROBOTLB_*` environment variables are read under the names and with the defaults existing installations use, except that `ROBOTLB_DEFAULT_LB_LOCATION` is empty by default: a new balancer without a location then goes to the location of its Primary IP, else to the zone of its network when the subnets share one, before `hel1` (M-L7), where `hel1` refused a Primary IP elsewhere and ignored the network; with the variable set nothing changes; `service-proxy-name` is empty by default (M-S1); with leader election on, only the leader reconciles; the health and readiness probes answer; with `hcloud-endpoint` set, every Hetzner Cloud request goes to that URL; every request names the build version in its User-Agent.

Status: covered

Tests: `TestUnsetSettingsTakeTheirDefaults`, `TestEveryEnvironmentVariableIsReadUnderItsName`, `TestNewSettingsFollowTheEnvironmentVariableNaming`, `TestBooleanFlagsWithoutAValueAreTrue`, `TestFlagsOverrideTheEnvironment`, `TestIntegerSettingsAreDecimal`, `TestEmptyEnvironmentVariablesKeepTheDefaults`, `TestDNSLabelClusterNameIsAccepted`, `TestServiceProxyNameIsEmptyOrALabelValue`, `TestResyncIntervalOfASecondToAYearIsAccepted`, `TestDefaultLBIntervalOfThreeSecondsIsAccepted`, `TestDefaultLBIntervalOfSixtySecondsIsAccepted`, `TestDefaultLBTimeoutOfOneSecondIsAccepted`, `TestDefaultLBTimeoutOfSixtySecondsIsAccepted`, `TestDefaultLBIntervalEqualToTheDefaultLBTimeoutIsAccepted`, `TestDefaultLBRetriesOfOneIsAccepted`, `TestDefaultLBRetriesOfFiveIsAccepted`, `TestDefaultIPModeCanBeSetToProxy`, `TestParseIPModeAcceptsVIPAndProxy`, `TestParseAlgorithmAcceptsRoundRobinAndLeastConnections`, `TestParseLevelAcceptsLevelNamesInAnyCaseAndTheirNumbers`, `TestEmptyLogLevelIsInfo`, `TestEmptyLogLevelFlagMeansInfo`, `TestRootCommandRunsWithTheConfigurationFromTheEnvironment`, `TestRunAnswersProbesAndNamesItsBuildVersionToHetzner`, `TestLeaseIsNamedAfterTheLeaderElectionID`, `TestE2EOnlyTheLeaderReconciles`, `TestHCloudEndpointIsEmptyOrAnHTTPOrHTTPSURL`, `TestHetznerRequestsGoToTheConfiguredEndpoint`, `TestLeaderHandsOverWithoutASecondBalancer`, `TestClientWithoutAnEndpointCallsThePublicAPI`

### N-P1

With an invalid configuration the process does not start, and the error names each offending setting by its flag and its environment variable, a boolean given as a flag included; a boolean flag without a value is `true`. Health check settings outside the Hetzner Cloud API's bounds (interval 3 to 60 seconds, timeout 1 to 60 seconds, retries 1 to 5) are invalid, and so is an `hcloud-endpoint` that is not empty or an http or https URL with a host and without credentials, query or fragment; that error never shows the value. A `default-lb-interval` below `default-lb-timeout` is invalid, with an error that names both, unless either of them is already rejected. A `service-proxy-name` that is neither empty nor a valid label value is invalid. An `hcloud-token` shorter than 16 characters is invalid too, and that error never shows the token.

Status: covered

Tests: `TestMissingHCloudTokenIsRejected`, `TestHCloudTokenShorterThanSixteenCharactersIsRejectedWithoutShowingIt`, `TestHCloudTokenOfSixteenCharactersIsAccepted`, `TestClusterNameThatIsNotADNSLabelIsRejected`, `TestResyncIntervalOutsideASecondToAYearIsRejected`, `TestUnknownDefaultLBAlgorithmIsRejected`, `TestUnknownDefaultIPModeIsRejected`, `TestUnknownLocalHealthCheckIsRejected`, `TestDefaultLBIntervalBelowThreeSecondsIsRejected`, `TestDefaultLBIntervalAboveSixtySecondsIsRejected`, `TestDefaultLBTimeoutBelowOneSecondIsRejected`, `TestDefaultLBTimeoutAboveSixtySecondsIsRejected`, `TestDefaultLBIntervalBelowTheDefaultLBTimeoutIsRejected`, `TestDefaultLBIntervalAndTimeoutAreComparedOnlyWhenBothAreValid`, `TestDefaultLBRetriesBelowOneIsRejected`, `TestDefaultLBRetriesAboveFiveIsRejected`, `TestNonPositiveMaxConcurrentReconcilesIsRejected`, `TestIntegerSettingThatIsNotADecimalIntegerIsRejected`, `TestBooleanSettingThatIsNotABooleanIsRejected`, `TestLBClassThatIsNotAQualifiedNameIsRejected`, `TestMetricsBindAddressThatIsNotHostAndPortIsRejected`, `TestMetricsBindAddressWithAPortOutside0To65535IsRejected`, `TestHealthProbeBindAddressThatIsNotHostAndPortIsRejected`, `TestHealthProbeBindAddressWithAPortOutside0To65535IsRejected`, `TestMetricsBindAddressWithAHostThatIsNotAnIPAddressOrLocalhostIsRejected`, `TestHealthProbeBindAddressWithAHostThatIsNotAnIPAddressOrLocalhostIsRejected`, `TestLeaderElectionNamespaceThatIsNotADNSLabelIsRejected`, `TestLeaderElectionIDThatIsNotADNSSubdomainIsRejected`, `TestHCloudEndpointThatIsNotAnHTTPOrHTTPSURLIsRejected`, `TestHCloudEndpointWithCredentialsIsRejectedWithoutShowingThem`, `TestBindAddressesAcceptHostAndPortOrZero`, `TestLeaderElectionNamespaceIsEmptyOrADNSLabel`, `TestServiceProxyNameThatIsNotALabelValueIsRejected`, `TestUnknownLogLevelIsRejected`, `TestUnknownLogFormatIsRejected`, `TestEveryRejectedSettingIsReported`, `TestParseIPModeRejectsAnyOtherSpelling`, `TestParseAlgorithmRejectsAnyOtherSpelling`, `TestParseLevelRejectsAnyOtherValue`, `TestParseFormatRejectsAnyOtherValue`, `TestRootCommandRefusesToStartWithAnInvalidConfiguration`, `TestBooleanFlagsAreParsedStrictlyWithTheOtherSettings`

### N-P2

Under leader election, a replica that is not the leader makes no Hetzner request.

Status: covered

Tests: `TestE2EOnlyTheLeaderReconciles`

### N-P3

Unless the log level is `off`, the controller's log level filters out no line klog writes through its own logger: the lines of the klog functions, and those of `klog.FromContext` for a context without a logger. klog hands its warning and fatal lines to that logger as info, so at `warn` and `error` its info lines are written too, and a fatal line is written before the process exits. At `off` no log line is written.

Limits: client-go calls that controller-runtime makes with its own logger in the context, such as those of the informers and of leader election, log through that logger, so their lines follow the controller's log level.

Status: covered

Tests: `TestKlogInfoAndWarningLinesAreWrittenAtLevelsWarnAndError`, `TestKlogFatalLineIsWrittenAtLevelWarnBeforeTheExit`, `TestNothingIsWrittenAtLevelOff`

### M-P2

The metrics endpoint serves the Hetzner Cloud API request metrics, the controller's reconcile metrics, and gauges of the served services as the last successful reconcile of this controller process left them: `robotlb_balancers_managed` counts the services with a balancer, `robotlb_services_targets_missing` those whose balancer refused targets, `robotlb_targets_dropped` the targets the limits of the balancer types left out, `robotlb_certificates_failed` the services whose managed certificate a successful reconcile found failed or refused, from that reconcile until it is issued or the managed domains change, a retry pending after it included, and `robotlb_certificates_pending` the other services whose managed certificate is not issued yet; no service counts in both. The controller remembers the failure only while it runs and until a release of the service completes or the service is forgotten by name (M-S4), so after a restart, a change of leader, a completed release or name-based cleanup a service whose certificate is not issued yet counts as pending once a successful reconcile finds it pending without a failure, until one finds a failure again. A service no longer counts once the Hetzner calls of a release end without an error, also when that release then fails to remove the finalizer. A service removed without a completed release is forgotten as M-S4 says. A paused Service that is not known to this controller process yet, after a restart included, counts as having a balancer when it is served, is not being deleted, carries the finalizer and has a published ingress address, with no target or certificate condition until a successful reconcile finds one; otherwise it does not count, also while a release of it fails. A reconcile that reads the pause leaves the gauges of an already known service unchanged. `robotlb_services_conflict_backoff` counts the services in the conflict wait of M-K1: a service counts from a status write conflict that is its reconcile's only failure, or from a conflict on the status clear or the finalizer removal that is its release's only failure, until a successful reconcile, a release whose Hetzner calls end without an error or name-based cleanup (M-S4), and a restart or a change of leader starts it at zero. A conflict on the finalizer removal that follows those Hetzner calls counts the service again. A 409 during a rate-limited reconcile or joined with another failure does not count, and an unrelated failure or a reconcile that reads the pause leaves the service counted. A service counts once however many conflicts it has had.

Status: covered

Tests: `TestSoleStatusConflictsCountInTheGaugeUntilASuccess`, `TestReleaseStatusConflictsBackOff`, `TestReleaseFinalizerConflictsBackOff`, `TestCompletedReleaseStartsTheConflictBackoffOver`, `TestPausedServiceKeepsItsStatusConflictCounted`, `TestCountedServiceStaysCountedOnEveryOtherExit`, `TestOtherWriteConflictsAreNotCounted`, `TestStatusConflictInARateLimitedOrJoinedFailureIsNotCounted`, `TestReleaseAndNameCleanupClearTheConflictBackoffGauge`, `TestRequestsAreCountedInTheMetricsRegistry`, `TestE2EMetricsEndpointServesHetznerRequestAndReconcileMetrics`, `TestServiceGaugesFollowTheReconciledServices`, `TestTwoReconcilersShareTheServiceGaugesOfARegistry`, `TestE2EMetricsEndpointServesTheServiceGauges`, `TestReleaseRetriedAfterAFailedFinalizerPatchCountsTheServiceOnce`, `TestMetricsServeTheServiceGaugesAndTheRateLimit`, `TestServiceCountsAsFailedFromARefusalUntilItsCertificateIsIssuedOrItsDomainsChange`, `TestRefusalSeenOnlyByAFailedReconcileLeavesThePendingCertificateAnnouncedOnceAndCountedAsPending`, `TestCompletedReleaseForgetsTheCertificateFailure`, `TestRestartCountsAPendingRetryAfterAFailureAsPendingUntilAFailureIsFoundAgain`, `TestReconcileThatReadsThePauseLeavesTheGaugesAsTheyWere`, `TestPausesFailuresAndFailedReleasesKeepWhatTheControllerRemembers`, `TestServiceWithoutFinalizerForgetsStateByName`, `TestPausedServiceGaugesAfterRestartFollowPublishedAddress`, `TestPausedServiceBeingDeletedOrNoLongerServedDoesNotCountAfterRestart`

## D. Deployment with the Helm chart

### M-D1

A values file written for robotlb's chart renders with this chart, and each of its keys lands where this chart puts it: `image.repository`, `image.tag`, `image.pullPolicy`, `imagePullSecrets`, `nameOverride`, `fullnameOverride`, `envs`, `existingSecrets`, `serviceAccount.create`, `.automount`, `.annotations`, `.name` and `.permissions`, `podAnnotations`, `podLabels`, `podSecurityContext`, `securityContext`, `resources`, `nodeSelector`, `tolerations` and `affinity`.

Status: covered

Tests: `charts/robotlb/tests/robotlb_values_test.yaml: renders a values file written for robotlb's chart`, `charts/robotlb/tests/robotlb_values_test.yaml: runs the image and pull settings the values name`, `charts/robotlb/tests/robotlb_values_test.yaml: names the objects after fullnameOverride and labels them with nameOverride`, `charts/robotlb/tests/robotlb_values_test.yaml: passes envs to the controller and existingSecrets as envFrom`, `charts/robotlb/tests/robotlb_values_test.yaml: creates the service account the values describe and runs the pod under it`, `charts/robotlb/tests/robotlb_values_test.yaml: grants the permissions as the rules of the cluster role`, `charts/robotlb/tests/robotlb_values_test.yaml: puts the pod settings on the pod and its container`, `charts/robotlb/tests/rbac_test.yaml: creates no ServiceAccount when serviceAccount.create is false`

### M-D2

The chart's ClusterRole grants creating and patching core events, which every event the controller raises needs, after the rules of `serviceAccount.permissions`, whatever they hold.

Status: covered

Tests: `charts/robotlb/tests/rbac_test.yaml: grants exactly the default permissions cluster-wide`, `charts/robotlb/tests/rbac_test.yaml: grants serviceAccount.permissions and core events cluster-wide`, `charts/robotlb/tests/rbac_test.yaml: grants core events when serviceAccount.permissions grants only events.k8s.io events`, `charts/robotlb/tests/rbac_test.yaml: grants core events with an empty serviceAccount.permissions`, `charts/robotlb/tests/robotlb_values_test.yaml: grants the permissions as the rules of the cluster role`

### N-D1

The chart renders no Secret: the Hetzner token stays in Secrets the operator owns.

Status: covered

Tests: `charts/robotlb/tests/secrets_test.yaml: renders no Secret with every optional object on and a token in envs`

### N-D2

The chart never puts the Hetzner token into the container's environment itself: with the token in a Secret listed in `existingSecrets`, the plain environment carries no `ROBOTLB_HCLOUD_TOKEN`.

Status: covered

Tests: `charts/robotlb/tests/deployment_test.yaml: never puts the Hetzner token in the plain environment`

### N-D3

Without leader election the chart renders no Role or RoleBinding for the lease.

Status: covered

Tests: `charts/robotlb/tests/leader_election_test.yaml: renders no lease Role or RoleBinding with leader election off`

### N-D4

More than one replica without leader election is refused at render time.

Status: covered

Tests: `charts/robotlb/tests/leader_election_test.yaml: refuses more than one replica with leader election off`

### N-D5

By default the chart renders nothing from `monitoring.coreos.com`.

Status: covered

Tests: `charts/robotlb/tests/monitoring_test.yaml: renders nothing from monitoring.coreos.com by default`
