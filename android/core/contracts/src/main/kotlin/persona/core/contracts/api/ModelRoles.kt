@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)

package persona.core.contracts.api

import kotlinx.serialization.KeepGeneratedSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonTransformingSerializer
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.WireSerializer

const val SUPERVISE_ROLE = "supervise"
const val MODEL_ROLE_LIMIT = 12

@Serializable
data class ModelRolesView(
    val revision: Long = 0,
    val roles: Map<String, ModelRole> = emptyMap(),
    @SerialName("default_role") val defaultRole: String? = null,
    /** Null on older hubs, empty when the hub supports role dispatch but has no eligible default. */
    @SerialName("effective_default_role") val effectiveDefaultRole: String? = null,
)

@KeepGeneratedSerializer
@Serializable(with = ModelRoleSerializer::class)
data class ModelRole(
    val tier: ModelProfileTier = ModelProfileTier(),
    @SerialName("built_in") val builtIn: Boolean = false,
    @SerialName("effective_resolved") val resolved: ResolvedBinding? = null,
    @SerialName("effective_permission") val effectivePermission: ResolvedPermission? = null,
    @SerialName("inherited") val inherit: Boolean = false,
    @SerialName("role_kind") val roleKind: String? = null,
) {
    /** Older hubs have only the reserved handle and built-in marker. */
    fun isSystem(id: String): Boolean = when (roleKind) {
        "system" -> true
        "worker" -> false
        else -> builtIn || id == SUPERVISE_ROLE
    }
}

/** The hub embeds the tier fields alongside the role's editor metadata. */
object ModelRoleSerializer : JsonTransformingSerializer<ModelRole>(ModelRoleFieldsSerializer) {
    private val roleFields = setOf("built_in", "effective_resolved", "effective_permission", "inherited", "role_kind")

    override fun transformDeserialize(element: JsonElement): JsonElement {
        val row = element as? JsonObject ?: return element
        return JsonObject(row.filterKeys(roleFields::contains) + ("tier" to row))
    }

    override fun transformSerialize(element: JsonElement): JsonElement {
        val row = element as? JsonObject ?: return element
        val tier = row["tier"] as? JsonObject ?: return row
        return JsonObject(tier + row.filterKeys(roleFields::contains))
    }
}

private object ModelRoleFieldsSerializer : WireSerializer<ModelRole>(ModelRole.generatedSerializer())

data class ModelRoleSaveInput(
    val revision: Long,
    val tier: ModelProfileTier,
    val previousId: String? = null,
    val inherit: Boolean = false,
    /** Null leaves the configured default as it is. False clears it if this role is the default. */
    val default: Boolean? = null,
) {
    fun toJson(): JsonObject = buildJsonObject {
        tier.toJson(roleContract = true).forEach { (name, value) -> put(name, value) }
        put("revision", revision)
        previousId?.takeIf(String::isNotBlank)?.let { put("previous_id", it) }
        if (inherit) put("inherit", true)
        default?.let { put("default", it) }
    }
}

sealed interface ModelRoleSave {
    data class Saved(val view: ModelRolesView) : ModelRoleSave
    data object Conflict : ModelRoleSave
}

/** The selected assistant has not enabled collaboration roles. */
class ModelRolesUnavailable : UnsupportedOperationException()
