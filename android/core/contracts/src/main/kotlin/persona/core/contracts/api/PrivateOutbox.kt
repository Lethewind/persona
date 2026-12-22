package persona.core.contracts.api

import kotlinx.serialization.Serializable

@Serializable
data class OutboxCommand(
    val action: String,
    val revision: String? = null,
    val id: String? = null,
    val text: String? = null,
)

@Serializable
data class OutboxRow(val id: String, val state: String, val reply: String? = null, val body: String? = null)

@Serializable
data class OutboxView(val session: String, val revision: String, val enabled: Boolean, val rows: List<OutboxRow>, val bound: Boolean = true, val full: Boolean = false, val archived: Int = 0) {
    val pending get() = rows.filter { it.state != "consumed" && it.state != "cancelled" }
}
