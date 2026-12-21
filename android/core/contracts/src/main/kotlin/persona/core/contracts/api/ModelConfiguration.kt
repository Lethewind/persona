@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)

package persona.core.contracts.api

import persona.core.contracts.CoreTextException
import persona.core.contracts.CoreText.Key
import persona.core.contracts.CoreText
import persona.core.contracts.WireSerializer
import kotlinx.serialization.KeepGeneratedSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put

/**
 * Settings › Model configuration (docs/assistant/model-config.md "API"): the hub owns the catalog of model uses ("purposes"); a purpose is a
 * real model consumer, never something the app invents. Bound to the active pairing.
 */
interface ModelConfiguration {
    /** Capture the owner when opening a page; every later request keeps that identity. */
    fun forManager(manager: String): ModelConfiguration {
        require(manager.isNotBlank())
        val source = this
        val owner = RequestManager(manager)
        return object : ModelConfiguration {
            override fun forManager(manager: String) = source.forManager(manager)
            override suspend fun catalog() = kotlinx.coroutines.withContext(owner) { source.catalog() }
            override suspend fun inheritanceCatalog() = kotlinx.coroutines.withContext(owner) { source.inheritanceCatalog() }
            override suspend fun purpose(id: String) = kotlinx.coroutines.withContext(owner) { source.purpose(id) }
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft) =
                kotlinx.coroutines.withContext(owner) { source.save(purpose, draft) }
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?) =
                kotlinx.coroutines.withContext(owner) { source.providerModels(provider, refresh, machine) }
            override suspend fun profiles() = kotlinx.coroutines.withContext(owner) { source.profiles() }
            override suspend fun applyProfile(id: String) = kotlinx.coroutines.withContext(owner) { source.applyProfile(id) }
            override suspend fun rollbackProfile() = kotlinx.coroutines.withContext(owner) { source.rollbackProfile() }
            override suspend fun saveProfile(id: String, input: ModelProfileSaveInput) =
                kotlinx.coroutines.withContext(owner) { source.saveProfile(id, input) }
            override suspend fun deactivateProfile() =
                kotlinx.coroutines.withContext(owner) { source.deactivateProfile() }
            override suspend fun deleteProfile(id: String, revision: Long?) =
                kotlinx.coroutines.withContext(owner) { source.deleteProfile(id, revision) }
            override suspend fun clearProfiles(revision: Long?) =
                kotlinx.coroutines.withContext(owner) { source.clearProfiles(revision) }
            override suspend fun switchSources() = kotlinx.coroutines.withContext(owner) { source.switchSources() }
            override suspend fun switchAll(request: persona.core.contracts.generated.ModelSwitchAllRequest) =
                kotlinx.coroutines.withContext(owner) { source.switchAll(request) }
            override suspend fun resetOverrides(request: persona.core.contracts.generated.ModelOverrideResetRequest) =
                kotlinx.coroutines.withContext(owner) { source.resetOverrides(request) }
            override suspend fun restoreOverrides(receipt: persona.core.contracts.generated.ModelOverrideUndoReceipt) =
                kotlinx.coroutines.withContext(owner) { source.restoreOverrides(receipt) }
            override suspend fun directionPins() = kotlinx.coroutines.withContext(owner) { source.directionPins() }
            override suspend fun putDirectionPin(direction: String, pin: persona.core.contracts.generated.ModelDirectionPinRequest) =
                kotlinx.coroutines.withContext(owner) { source.putDirectionPin(direction, pin) }
            override suspend fun deleteDirectionPin(direction: String) =
                kotlinx.coroutines.withContext(owner) { source.deleteDirectionPin(direction) }
            override suspend fun conversationPicks() = kotlinx.coroutines.withContext(owner) { source.conversationPicks() }
            override suspend fun followAcrossAgents() = kotlinx.coroutines.withContext(owner) { source.followAcrossAgents() }
            override suspend fun setFollowAcrossAgents(on: Boolean) =
                kotlinx.coroutines.withContext(owner) { source.setFollowAcrossAgents(on) }
        }
    }

    /** `GET /api/v1/model-config`; [ModelConfigurationUnsupported] from hubs without it. */
    suspend fun catalog(): ModelCatalog

    /**
     * `GET /api/v1/model-config?view=inheritance`: opt-in inheritance catalog (`layout_version = 1`, `counts`,
     * per-purpose `inheritance` and reset previews). Older hubs/Managers omit `layout_version` and return the legacy
     * catalog.
     */
    suspend fun inheritanceCatalog(): ModelCatalog = catalog()

    /** `GET /api/v1/model-config/purposes/{id}`; [ModelPurposeNotFound] for an id the hub does not have. */
    suspend fun purpose(id: String): ModelPurposeDetail

    /** `PATCH /api/v1/model-config/purposes/{id}` with the purpose's revision; another device's edit is a [ModelPurposeSave.Conflict]. */
    suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft): ModelPurposeSave

    /**
     * `GET /api/v1/model-config/providers/{id}/models` (#943): a launcher provider's /model list, asked on a machine that
     * has the launcher ([machine] first: the purpose's own, where it runs). null: an older hub, or a provider with no list
     * to ask for (extensions bring theirs, APIs have none).
     */
    // No default body: a wrapper that forgot to pass it on answered "no list" without a word (the DI one did).
    suspend fun providerModels(provider: String, refresh: Boolean = false, machine: String? = null): ProviderModels?

    /** `GET /api/v1/model-profiles`; null when an older hub does not expose model profiles (404). */
    suspend fun profiles(): ModelProfilesView? = null

    /** `POST /api/v1/model-profiles/{id}/apply`: switches to profile [id] atomically. */
    suspend fun applyProfile(id: String): ModelProfilesView = throw ModelConfigurationUnsupported()

    /** `POST /api/v1/model-profiles/rollback`: rolls back the most recent profile switch. */
    suspend fun rollbackProfile(): ModelProfilesView = throw ModelConfigurationUnsupported()

    /** `PUT /api/v1/model-profiles/{id}` with revision; 409 returns [ModelProfileSave.Conflict]. */
    suspend fun saveProfile(id: String, input: ModelProfileSaveInput): ModelProfileSave = throw ModelConfigurationUnsupported()

    /** `POST /api/v1/model-profiles/deactivate`: turns off the active profile without altering live model settings. */
    suspend fun deactivateProfile(): ModelProfilesView = throw ModelConfigurationUnsupported()

    /** `DELETE /api/v1/model-profiles/{id}?revision=`: deletes one profile; 409 returns [ModelProfileSave.Conflict]. */
    suspend fun deleteProfile(id: String, revision: Long? = null): ModelProfileSave = throw ModelConfigurationUnsupported()

    /** `DELETE /api/v1/model-profiles?revision=`: clears all saved profiles and rollback history; 409 returns Conflict. */
    suspend fun clearProfiles(revision: Long? = null): ModelProfileSave = throw ModelConfigurationUnsupported()

    /** `GET /api/v1/model-config/switch-sources`: what Switch all models can name (docs/assistant/model-config.md "Switch all models"). */
    suspend fun switchSources(): persona.core.contracts.generated.ModelSwitchSources = throw ModelConfigurationUnsupported()

    /**
     * `POST /api/v1/model-config/switch-all`, a preview (dry_run) or the switch. The hub checks expected_revision before
     * a preview too: 409 returns [ModelSwitchAllOutcome.Conflict], and the catalog must be read again for the new one.
     */
    suspend fun switchAll(request: persona.core.contracts.generated.ModelSwitchAllRequest): ModelSwitchAllOutcome =
        throw ModelConfigurationUnsupported()

    /**
     * `POST /api/v1/model-config/overrides/reset`: previews or atomically resets model overrides in [request]'s scope.
     * A stale `expected_revision` (409) returns [ModelOverrideResetOutcome.Conflict].
     */
    suspend fun resetOverrides(request: persona.core.contracts.generated.ModelOverrideResetRequest): ModelOverrideResetOutcome =
        throw ModelConfigurationUnsupported()

    /** `POST /api/v1/model-config/overrides/restore` with a switch's receipt: 409 and 410 (expired) are outcomes. */
    suspend fun restoreOverrides(receipt: persona.core.contracts.generated.ModelOverrideUndoReceipt): ModelRestoreOutcome =
        throw ModelConfigurationUnsupported()

    /**
     * `GET /api/v1/model-config/direction-pins`: the direction pins and, from a server that lists them, every direction
     * lead (docs/assistant/model-config.md "Direction pins"). [ModelConfigurationUnsupported] from an older hub.
     */
    suspend fun directionPins(): persona.core.contracts.generated.ModelDirectionPins = throw ModelConfigurationUnsupported()

    /** `PUT /api/v1/model-config/direction-pins/{direction}`: pins a direction lead and the Agents it starts. */
    suspend fun putDirectionPin(direction: String, pin: persona.core.contracts.generated.ModelDirectionPinRequest):
        persona.core.contracts.generated.ModelDirectionPin = throw ModelConfigurationUnsupported()

    /** `DELETE /api/v1/model-config/direction-pins/{direction}`: the direction follows the defaults again. */
    suspend fun deleteDirectionPin(direction: String): Unit = throw ModelConfigurationUnsupported()

    /** `GET /api/v1/model-config/conversation-picks`: the conversations with a model of their own, each saying whether it is pinned. */
    suspend fun conversationPicks(): persona.core.contracts.generated.ModelConversationPicks = throw ModelConfigurationUnsupported()

    /**
     * `GET /api/v1/assistant` and `GET /api/v1/assistant/segments`: assistant.follow_defaults_across_agents and whether it
     * can take effect (docs/assistant/model-config.md "Handing off to another kind of agent"). null from a hub without it.
     */
    suspend fun followAcrossAgents(): ModelFollowAcrossAgents? = null

    /** `PUT /api/v1/assistant` with follow_defaults_across_agents; [ModelConfigurationUnsupported] when the hub did not take it. */
    suspend fun setFollowAcrossAgents(on: Boolean): ModelFollowAcrossAgents = throw ModelConfigurationUnsupported()
}

/**
 * assistant.follow_defaults_across_agents ([on]): a conversation that follows the defaults is handed off on its next
 * message when they move to another kind of agent. A handoff is a conversation segment switch, so it takes effect only
 * with conversation segments on ([segments]).
 */
data class ModelFollowAcrossAgents(val on: Boolean, val segments: Boolean)

/** What [ModelConfiguration.switchAll] answered. */
sealed interface ModelSwitchAllOutcome {
    data class Done(val result: persona.core.contracts.generated.ModelSwitchAllResult) : ModelSwitchAllOutcome
    /** The models changed since the catalog's revision was read (409). */
    data object Conflict : ModelSwitchAllOutcome
}

/** What [ModelConfiguration.resetOverrides] answered. */
sealed interface ModelOverrideResetOutcome {
    data class Done(val result: persona.core.contracts.generated.ModelOverrideResetResult) : ModelOverrideResetOutcome
    /** The models changed since the catalog's revision was read (409). */
    data object Conflict : ModelOverrideResetOutcome
}

/** What [ModelConfiguration.restoreOverrides] answered. */
sealed interface ModelRestoreOutcome {
    data object Restored : ModelRestoreOutcome
    /** The models changed after the switch, so it cannot be undone as it was (409). */
    data object Conflict : ModelRestoreOutcome
    /** The receipt's 10 minutes passed (410). */
    data object Expired : ModelRestoreOutcome
}

/** [LauncherModels] for model configuration, and the machine whose CLI answered. */
@Serializable
data class ProviderModels(
    val agent: String = "",
    val models: List<AgentModel> = emptyList(),
    val locked: String? = null,
    val machine: String = "",
    @SerialName("local_default") val localDefault: LocalCLIDefault? = null,
    @SerialName("effort_rule") val effortRule: String? = null,
    @SerialName("model_policy") val modelPolicy: String? = null,
) {
    fun toLauncherModels(): LauncherModels = LauncherModels(
        agent = agent,
        models = models,
        locked = locked,
        localDefault = localDefault,
        effortRule = effortRule,
        modelPolicy = modelPolicy,
    )
}

/** The hub predates unified model configuration (its routes answer 404 without an error body). */
class ModelConfigurationUnsupported : CoreTextException(CoreText.of(Key.ModelConfigurationUnsupported))

/** The hub has model configuration but not this purpose (a task that was deleted, an extension that went away). */
class ModelPurposeNotFound(message: String) : Exception(message)

sealed interface ModelPurposeSave {
    data class Saved(val detail: ModelPurposeDetail) : ModelPurposeSave
    /** The revision moved on (another device saved first); the draft is kept and nothing was written. */
    data object Conflict : ModelPurposeSave
}

@Serializable
data class OrchestratorSpec(
    @SerialName("default_planner") val defaultPlanner: String? = null,
    @SerialName("default_executor") val defaultExecutor: String? = null,
)

@Serializable
data class OrchestratorConfig(
    @SerialName("planner") val planner: String? = null,
    @SerialName("executor") val executor: String? = null,
) {
    val isEmpty: Boolean
        get() = planner.isNullOrBlank() && executor.isNullOrBlank()

    fun normalized(): OrchestratorConfig? {
        val p = planner?.trim()?.takeIf { it.isNotEmpty() }
        val e = executor?.trim()?.takeIf { it.isNotEmpty() }
        return if (p == null && e == null) null else OrchestratorConfig(planner = p, executor = e)
    }

    fun toJson(): JsonObject = buildJsonObject {
        planner?.trim()?.takeIf { it.isNotEmpty() }?.let { put("planner", it) }
        executor?.trim()?.takeIf { it.isNotEmpty() }?.let { put("executor", it) }
    }
}

@KeepGeneratedSerializer
@Serializable(with = ResolvedBindingSerializer::class)
data class ResolvedBinding(
    @SerialName("provider") val provider: String? = null,
    @SerialName("provider_name") val providerName: String? = null,
    @SerialName("model") val model: String? = null,
    @SerialName("model_name") val modelName: String? = null,
    @SerialName("effort") val effort: String? = null,
    @SerialName("origin_kind") val originKind: String? = null,
    @SerialName("origin_label") val originLabel: String? = null,
    @SerialName("origin_file") val originFile: String? = null,
    @SerialName("jump_target") val jumpTarget: String? = null,
    @SerialName("warning") val warning: String? = null,
    @SerialName("warning_target") val warningTarget: String? = null,
    @SerialName("ignored_model") val ignoredModel: String? = null,
    @SerialName("suggested_model") val suggestedModel: String? = null,
    @SerialName("model_efforts") val modelEfforts: List<String> = emptyList(),
    @SerialName("orchestrator") val orchestrator: OrchestratorConfig? = null,
)

@Serializable
data class ResolvedPermission(
    val mode: String? = null,
    @SerialName("source_kind") val sourceKind: String = "",
    @SerialName("source_label") val sourceLabel: String = "",
    @SerialName("source_purpose_id") val sourcePurposeId: String? = null,
    @SerialName("parent_broken") val parentBroken: Boolean? = null,
    @SerialName("broken_parent_id") val brokenParentId: String? = null,
    @SerialName("broken_parent_name") val brokenParentName: String? = null,
    @SerialName("implicit_bypass") val implicitBypass: Boolean? = null,
    @SerialName("fallback_mode") val fallbackMode: String? = null,
    @SerialName("fallback_source_kind") val fallbackSourceKind: String? = null,
    @SerialName("fallback_source_label") val fallbackSourceLabel: String? = null,
    @SerialName("fallback_implicit_bypass") val fallbackImplicitBypass: Boolean? = null,
)

@KeepGeneratedSerializer
@Serializable(with = ModelBindingSerializer::class)
data class ModelBinding(
    @SerialName("provider") val provider: String? = null,
    @SerialName("model") val model: String? = null,
    @SerialName("effort") val effort: String? = null,
    @SerialName("permission_mode") val permissionMode: String? = null,
    @SerialName("orchestrator") val orchestrator: OrchestratorConfig? = null,
)

@KeepGeneratedSerializer
@Serializable(with = ModelProviderSerializer::class)
data class ModelProvider(
    @SerialName("id") val id: String,
    @SerialName("name") val name: String = "",
    /** launcher | api | extension. */
    @SerialName("kind") val kind: String = "launcher",
    /** messages | responses | chat, for API providers. */
    @SerialName("api") val api: String? = null,
    @SerialName("model") val model: String? = null,
    @SerialName("machines") val machines: List<String> = emptyList(),
    @SerialName("hidden") val hidden: Boolean = false,
    @SerialName("has_key") val hasKey: Boolean = false,
    @SerialName("source") val source: String? = null,
    @SerialName("agent") val agent: String? = null,
    @SerialName("chat_effort") val chatEffort: Boolean = false,
    @SerialName("effort") val effort: String? = null,
    @SerialName("permission_modes") val permissionModes: List<String>? = null,
) {
    val displayName: String get() = name.ifBlank { id }
}

@KeepGeneratedSerializer
@Serializable(with = ModelPurposeSerializer::class)
data class ModelPurpose(
    @SerialName("id") val id: String,
    @SerialName("name") val name: String = "",
    @SerialName("group") val group: String = "",
    /** What the purpose is for, one sentence in the request's language (#5086); a task's, an extension's and an older hub's have none. */
    @SerialName("description") val description: String? = null,
    /** launcher | api | extension. */
    @SerialName("kind") val kind: String = "launcher",
    @SerialName("parent") val parent: String? = null,
    @SerialName("machine_id") val machineId: String? = null,
    @SerialName("override") val override: ModelBinding = ModelBinding(),
    @SerialName("effective") val effective: ModelBinding = ModelBinding(),
    @SerialName("revision") val revision: Long = 0,
    @SerialName("inherited_from") val inheritedFrom: String? = null,
    /** The hub's own sentence when something is wrong (offline, protocol mismatch, missing provider). */
    @SerialName("status") val status: String? = null,
    /** The fields this purpose takes; hubs that leave it out take provider and model. */
    @SerialName("fields") val fields: List<String>? = null,
    /** The providers it can use; without the list, the providers of the same kind. */
    @SerialName("provider_ids") val providerIds: List<String>? = null,
    /** Candidate chains for an extension's own purpose. Older hubs omit this field. */
    val candidates: ModelCandidates? = null,
    @SerialName("effective_resolved") val effectiveResolved: ResolvedBinding? = null,
    @SerialName("effective_permission") val effectivePermission: ResolvedPermission? = null,
    @SerialName("inheritance") val inheritance: persona.core.contracts.generated.ModelPurposeInheritance? = null,
    @SerialName("launch") val launch: String? = null,
    @SerialName("category_id") val categoryId: String? = null,
) {
    val displayName: String get() = name.ifBlank { id }

    /** [description] when it says something. */
    val about: String? get() = description?.trim()?.takeIf(String::isNotEmpty)

    fun supports(field: String): Boolean = field in (fields ?: listOf("provider", "model"))

    /** What is in effect, piece by piece: the provider's name, the model, the effort. Empty when nothing is configured. */
    fun summaryParts(providers: List<ModelProvider> = emptyList()): List<CoreText> = listOfNotNull(
        effective.provider?.takeIf { it.isNotBlank() }?.let { id -> CoreText.plain(providers.firstOrNull { it.id == id }?.displayName ?: id) },
        effective.model?.takeIf { it.isNotBlank() }?.let(CoreText::plain),
        effective.effort?.takeIf { it.isNotBlank() }?.let { CoreText.of(Key.ModelEffort, it) },
    )

    /** The providers to offer: the hub's list (or the same kind), hidden ones only while this purpose refers to them. */
    fun providersFrom(providers: List<ModelProvider>): List<ModelProvider> = providers.filter {
        (providerIds?.contains(it.id) ?: (it.kind == kind)) &&
            (!it.hidden || it.id == override.provider || it.id == effective.provider)
    }
}

@KeepGeneratedSerializer
@Serializable(with = ModelCatalogSerializer::class)
data class ModelCatalog(
    @SerialName("purposes") val purposes: List<ModelPurpose> = emptyList(),
    @SerialName("providers") val providers: List<ModelProvider> = emptyList(),
    /** The revision a Switch all models request must name; absent from hubs before the inheritance layout. */
    @SerialName("overrides_revision") val overridesRevision: String? = null,
    /** Whether the Manager and the Hub both offer Switch all models. */
    @SerialName("switch_all") val switchAll: Boolean = false,
    /** The layout version advertised by `?view=inheritance` (`1` for the unified three-default layout). */
    @SerialName("layout_version") val layoutVersion: Int? = null,
    /** Server-computed override counts for the inheritance layout. */
    @SerialName("counts") val counts: persona.core.contracts.generated.ModelInheritanceCounts? = null,
    /** Whether the Hub and selected Manager both support atomic override reset and restore commands. */
    @SerialName("override_writes") val overrideWrites: Boolean = false,
) {
    val hasInheritanceLayout: Boolean
        get() = layoutVersion == 1 && !overridesRevision.isNullOrBlank() && counts != null

    val canWriteInheritanceOverrides: Boolean
        get() = hasInheritanceLayout && overrideWrites
}

@KeepGeneratedSerializer
@Serializable(with = ModelPurposeDetailSerializer::class)
data class ModelPurposeDetail(
    @SerialName("purpose") val purpose: ModelPurpose,
    @SerialName("providers") val providers: List<ModelProvider> = emptyList(),
)

/**
 * The edit of one purpose. An empty field means "inherit", never an empty override; switching providers drops the
 * model and effort chosen for the old one. The app does not edit the runtime: edits leave it alone, only [Restore]
 * clears it (as iOS does).
 */
data class ModelConfigurationDraft(
    val provider: String = "", val model: String = "", val effort: String = "", val clearsRuntime: Boolean = false,
    val candidates: CandidateDraft? = null, val permissionMode: String = "",
    val orchestrator: OrchestratorConfig? = null,
) {
    fun choosingProvider(id: String): ModelConfigurationDraft =
        if (id == provider) this else copy(provider = id, model = "", effort = "", permissionMode = "", orchestrator = null, clearsRuntime = false)

    /** The PATCH body: the revision, and only the fields [purpose] takes; blank ones go as null (restore inheritance). */
    fun patch(purpose: ModelPurpose): JsonObject = buildJsonObject {
        put("revision", purpose.revision)
        val change = candidates?.change(purpose)
        if (change != null) put("candidates", change)
        val binding = purpose.override
        val normalizedOrch = orchestrator?.normalized()
        val existingOrch = binding.orchestrator?.normalized()
        val bindingChanged = provider.trim() != binding.provider.orEmpty() ||
            model.trim() != binding.model.orEmpty() ||
            effort.trim() != binding.effort.orEmpty() ||
            permissionMode.trim() != binding.permissionMode.orEmpty() ||
            normalizedOrch != existingOrch
        if (change == null || clearsRuntime || bindingChanged) {
            for ((key, value) in listOf("provider" to provider, "model" to model, "effort" to effort)) {
                if (purpose.supports(key)) put(key, value.trim().takeIf { it.isNotEmpty() }?.let(::JsonPrimitive) ?: JsonNull)
            }
            if (purpose.kind == "launcher" && purpose.supports("permission_mode")) {
                put("permission_mode", permissionMode.trim().takeIf { it.isNotEmpty() }?.let(::JsonPrimitive) ?: JsonNull)
            }
            if (purpose.kind == "launcher" && (purpose.supports("model") || purpose.supports("orchestrator") || existingOrch != null)) {
                if (normalizedOrch != null) {
                    put("orchestrator", normalizedOrch.toJson())
                } else if (existingOrch != null) {
                    put("orchestrator", JsonNull)
                }
            }
        }
        if (clearsRuntime && purpose.supports("runtime")) put("runtime", JsonNull)
    }

    companion object {
        /** Reset to defaults: every override of the purpose cleared, the runtime set elsewhere too (#5077). */
        val Restore = ModelConfigurationDraft(clearsRuntime = true)

        fun from(purpose: ModelPurpose) = ModelConfigurationDraft(
            purpose.override.provider.orEmpty(), purpose.override.model.orEmpty(), purpose.override.effort.orEmpty(),
            candidates = purpose.extensionCandidates()?.draft(),
            permissionMode = purpose.override.permissionMode.orEmpty(),
            orchestrator = purpose.override.orchestrator?.normalized(),
        )
    }
}

object ResolvedBindingSerializer : WireSerializer<ResolvedBinding>(ResolvedBinding.generatedSerializer())
object ModelBindingSerializer : WireSerializer<ModelBinding>(ModelBinding.generatedSerializer())
object ModelProviderSerializer : WireSerializer<ModelProvider>(ModelProvider.generatedSerializer())
object ModelPurposeSerializer : WireSerializer<ModelPurpose>(ModelPurpose.generatedSerializer())
object ModelCatalogSerializer : WireSerializer<ModelCatalog>(ModelCatalog.generatedSerializer())
object ModelPurposeDetailSerializer : WireSerializer<ModelPurposeDetail>(ModelPurposeDetail.generatedSerializer())
