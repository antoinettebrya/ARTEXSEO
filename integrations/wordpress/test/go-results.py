"""Report Go test outcomes and require the WordPress integration to run."""

import json
import os
import sys
from pathlib import Path

events, report = map(Path, sys.argv[1:3])
go_status = int(sys.argv[3])
labels = {"pass": "PASS", "fail": "FAIL", "skip": "SKIPPED"}
outcomes = {}
package_failures = set()

with events.open() as source:
    for line in source:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            print(line.rstrip())
            continue
        kind, test = event["Action"], event.get("Test")
        if kind in ("output", "build-output"):
            output = event.get("Output", "")
            if "Setup token for the /setup page" not in output:
                print(output, end="")
        if kind in labels and test:
            outcomes[test] = labels[kind]
        elif kind in ("fail", "build-fail"):
            package_failures.add(event.get("Package", "Go packages"))

required = {
    "TestWordPressConnectorBoundary",
    "TestWordPressLedgerUpgradeRetainsConnectionAndHistory",
    "TestWordPressExecutionReadbackKeepsOriginalBytes",
    "TestWordPressPublicBodyTypography",
    "TestWordPressStructuredPublicTemplate",
    "TestWordPressReleaseDirectoryPaths",
    "TestWordPressR401",
    "TestWordPressR401/ApprovalVersion",
    "TestWordPressR401/ApprovalMembership",
    "TestWordPressR401/DailyActionBudget",
    "TestWordPressR401/ConcurrentEdits",
}
required.update(
    f"TestWordPressR401/ApprovalMembership/{member}_{change}"
    for member in ("requester", "reviewer")
    for change in ("role_changed", "revision_changed", "membership_revoked", "account_disabled")
)

if os.environ.get("ARTEX_WP_FIXTURE_REQUIRE_BROWSER") == "1":
    required.update({"TestWordPressR401/Chromium_1440", "TestWordPressR401/Chromium_412"})

if len(sys.argv) > 4 and sys.argv[4] == "rc1-seo":
    runtime = "TestWordPressRC1SEO"
    required = {runtime, runtime + "/CreateWithImageAndIndependentQA", runtime + "/ExistingManagedPage",
                runtime + "/ExistingPlainMetadataRecapture"}

if len(sys.argv) > 4 and sys.argv[4] == "v3":
    workflow = "TestWordPressR504/SharedWorkflowAndMonitoring"
    required = {"TestWordPressR504", workflow, workflow + "/LedgerIntegrity",
                workflow + "/PeriodicPauseResumeAndCancel", workflow + "/FollowUpUpdateAndRecovery",
                workflow + "/NativeTypographyEntersMonitoring", workflow + "/QuotaWaitRechecksExpiredEvidence",
                workflow + "/FollowUpUpdateAndRecovery/DailyQuotaResumesAfterUTCReset",
                workflow + "/LastMonitorRetryAndFairAdmission", workflow + "/ReservedConditionalRestore",
                workflow + "/ManualDiagnosticRemainsReadOnly",
                workflow + "/RevocationBlocksDraftContinuation",
                "TestWordPressR504/DraftAndResponseRecovery",
                "TestWordPressR504/LocalizedPublicTypography",
                "TestWordPressR504/SourceLineageWorkflow/MissingHashReapproved",
                "TestWordPressR504/SourceLineageWorkflow/ChangedSourceBlocked",
                "TestWordPressR504/SourceLineageWorkflow/StructuredUpdatePreservesBytes",
                "TestWordPressR504/SourceLineageWorkflow/LegacyPlainUpdate",
                "TestWordPressR504/StructuredBodyAndDirectory",
                "TestWordPressR504/PermissionsPublishAndReplay", "TestWordPressR504/ConcurrentCASAndConditionalRestoration",
                "TestWordPressR504/PermissionsPublishAndReplay/LifecycleAndPersistentCacheRecovery",
                "TestWordPressR504/ManualEditBlocksStaleGrant"}
    required.update(f"TestWordPressR504/StructuredBodyAndDirectory/{case}" for case in (
        "EnglishQuoteTypography", "GermanQuoteTypography", "ChangedListNumber", "ChangedCaption",
    ))
    if os.environ.get("ARTEX_WP_FIXTURE_REQUIRE_BROWSER") == "1":
        required.update({workflow + "/SEOChromium_1440", workflow + "/SEOChromium_412",
                         workflow + "/FollowUpUpdateAndRecovery/RecoveryChromium_1440",
                         workflow + "/FollowUpUpdateAndRecovery/RecoveryChromium_412"})

if len(sys.argv) > 4 and sys.argv[4] == "v3-media":
    required = {"TestWordPressR603Media", "TestWordPressR603ImageWorkflow", "TestWordPressR604CreateRoutes", "TestWordPressR604TopicWorkflow"}
    required.update(f"TestWordPressR603Media/{case}" for case in (
        "ImportRecoveryAndReplay", "SecondAndReplacementAssets", "DraftPublishAndFeaturedCAS",
        "UpdateAndConditionalRestore",
    ))
    required.update(f"TestWordPressR603ImageWorkflow/{case}" for case in (
        "ZeroImages", "OneImage", "MultipleImagesLostMediaResponse",
        "StructuredUpdateRetainsProtectedBodyAndThumbnail",
    ))

if len(sys.argv) > 4 and sys.argv[4] == "v3-managed":
    required = {"TestWordPressR604ManagedBridge", "TestWordPressR604ManagedWorkflow",
                "TestWordPressR604ManagedWorkflow/GSCObservationGatesSearchOnly"}
    required.update(f"TestWordPressR604ManagedBridge/{case}" for case in (
        "SignedKeysetInventory", "post", "page", "IncrementalInventory",
    ))
    required.update(f"TestWordPressR604ManagedWorkflow/{case}" for case in (
        "NestedPageTwoUpdatesAndUnchanged", "OrdinaryPage", "StaticHomepage", "UnresolvedNoOpDoesNotReadmit",
    ))

if len(sys.argv) > 4 and sys.argv[4] == "template-sources":
    required = {"TestWordPressR604TemplateSources"}
    required.update(f"TestWordPressR604TemplateSources/{case}" for case in (
        "RealClassicThemeResolution", "BlockDatabasePrecedenceAndNavigation",
    ))
    native = "TestWordPressR604TemplateSources/BlockDatabasePrecedenceAndNavigation/NativeBlockTemplateApplyAndRestore"
    required.update({native, native + "/wp_template", native + "/wp_template_part"})
    file_override = "TestWordPressR604TemplateSources/BlockDatabasePrecedenceAndNavigation/FileBackedOverrideLifecycle"
    required.update({file_override, file_override + "/wp_template", file_override + "/wp_template_part"})
    sources = "TestWordPressR604TemplateSources/BlockDatabasePrecedenceAndNavigation/"
    required.update({sources + "SignedFileSourceRead", sources + "SignedDatabaseSourceRead", sources + "StyledAttributesLifecycle"})

if len(sys.argv) > 4 and sys.argv[4] == "theme-artifact":
    required = {
        "TestWordPressThemeArtifactLifecycle",
        "TestWordPressThemeArtifactLifecycle/SharedRuntimePreviewVisualAndPublish",
        "TestWordPressThemeArtifactLifecycle/SharedRuntimeRemoteWorkers",
    }

if len(sys.argv) > 4 and sys.argv[4] == "theme-artifact-batches":
    runtime = "TestWordPressThemeArtifactLifecycle"
    required = {runtime, *(f"{runtime}/{scenario}" for scenario in (
        "SharedRuntimeLargeImpactUnixSocket", "SharedRuntimeLargeImpactRemoteNodes",
        "SharedRuntimeSingleRemoteWorker",
    ))}

if len(sys.argv) > 4 and sys.argv[4] == "template-directory-runtime":
    required = {"TestWordPressTemplateDirectoryRuntime"}

if len(sys.argv) > 4 and sys.argv[4] == "template-batch-runtime":
    runtime = "TestWordPressTemplateBatchRuntime"
    required = {runtime, *(f"{runtime}/{scenario}" for scenario in (
        "whole_scope", "last_preview_blocked", "later_public_mismatch",
    ))}

if len(sys.argv) > 4 and sys.argv[4] == "template-large-batch-runtime":
    runtime = "TestWordPressTemplateLargeBatchRuntime"
    scenarios = ("257_whole_scope", "257_last_preview_blocked", "512_later_public_mismatch")
    if len(sys.argv) > 5 and sys.argv[5]:
        if sys.argv[5] not in scenarios:
            sys.exit("Unknown required template acceptance scenario")
        scenarios = (sys.argv[5],)
    required = {runtime, *(f"{runtime}/{scenario}" for scenario in scenarios)}

if len(sys.argv) > 4 and sys.argv[4] in ("shared-native-block-runtime", "elementor-runtime"):
    if sys.argv[4] == "shared-native-block-runtime":
        runtime = "TestWordPressNativeBlockSharedRuntime"
        required = {runtime, "TestWordPressTemplateResponsivePublicProof",
                    "TestWordPressTemplateResponsivePublicProof/DirectoryRouteStyleApplicability"}
        required.update(f"{runtime}/{scenario}" for scenario in ("render_500_lost_restore", "render_500_conflict"))
    else:
        runtime = "TestSEOElementorSharedRecovery"
        required = {runtime, runtime + "/directory_short_cache"}
    required.update(f"{runtime}/{scenario}" for scenario in (
        "short_cache", "persistent_cache_lost_restore", "conflict", "revoked",
    ))

with report.open("a") as dest:
    def record(status, name):
        print(f"{status} {name}")
        print(f"{status} {name}", file=dest)

    for test, status in outcomes.items():
        record(status, test)
    for test in sorted(required - outcomes.keys()):
        record("FAIL", f"{test} did not run")
    for test in sorted(t for t in required if outcomes.get(t) == "SKIPPED"):
        record("FAIL", f"{test} is required")
    if go_status and "FAIL" not in outcomes.values():
        record("FAIL", "Go test command (" + ", ".join(sorted(package_failures)) + ")")

if go_status or any(outcomes.get(t) != "PASS" for t in required):
    sys.exit(1)
