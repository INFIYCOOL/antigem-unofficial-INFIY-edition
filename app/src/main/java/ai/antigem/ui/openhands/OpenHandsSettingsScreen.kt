package ai.antigem.ui.openhands

import ai.antigem.data.agent.openhands.OpenHandsJob
import ai.antigem.data.agent.openhands.OpenHandsState
import ai.antigem.data.agent.openhands.OpenHandsStatus
import ai.antigem.ui.claude.ClaudeCard
import ai.antigem.ui.settings.SettingsSection
import ai.antigem.ui.settings.search.searchableSetting
import ai.antigem.i18n.L
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Refresh
import androidx.compose.material.icons.outlined.Visibility
import androidx.compose.material.icons.outlined.VisibilityOff
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch

/**
 * Settings → OpenHands: the CLI the bridge installs (`openhands-ai`), the model and API key its turns run with, and
 * the install's log while it runs.
 */
@Composable
fun OpenHandsSettingsScreen() {
    val backend = ai.antigem.ui.chat.ChatViewModelHolder.peek()?.openHandsBackend
    if (backend == null) {
        Column(Modifier.fillMaxSize().padding(16.dp)) { Text("Open a chat first") }
        return
    }
    val state by backend.state.collectAsStateWithLifecycle()
    val status by backend.status.collectAsStateWithLifecycle()
    val job by backend.installJob.collectAsStateWithLifecycle()
    val scope = rememberCoroutineScope()

    var model by remember { mutableStateOf("") }
    var baseUrl by remember { mutableStateOf("") }
    var apiKey by remember { mutableStateOf("") }
    var showKey by remember { mutableStateOf(false) }
    var saved by remember { mutableStateOf<String?>(null) }

    LaunchedEffect(status?.model, status?.baseUrl) {
        model = status?.model.orEmpty()
        baseUrl = status?.baseUrl.orEmpty()
    }

    Column(
        Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(14.dp)
    ) {
        StateCard(state, status, installing = job?.running == true) { scope.launch { backend.refreshStatus() } }

        ClaudeCard(
            Modifier.searchableSetting(
                SettingsSection.OPENHANDS, L.settings.openHands.installOpenHands,
                keywords = "openhands cli install update pip uv pipx"
            )
        ) {
            Text("Install OpenHands", fontWeight = FontWeight.Bold, fontSize = 14.sp)
            Spacer(Modifier.height(6.dp))
            Text(
                "The server installs the CLI in the background (uv, then pipx, then pip). It needs Python 3.12 or newer.",
                fontSize = 12.sp, color = MaterialTheme.colorScheme.onSurfaceVariant
            )
            Spacer(Modifier.height(10.dp))
            Row(verticalAlignment = Alignment.CenterVertically) {
                Button(onClick = { scope.launch { backend.install() } }, enabled = job?.running != true) {
                    Text(if (status?.installed == true) "Update" else "Install")
                }
                if (job?.running == true) {
                    Spacer(Modifier.size(10.dp))
                    CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp)
                    Spacer(Modifier.size(8.dp))
                    Text("Installing…", fontSize = 12.sp)
                }
            }
            InstallLog(job)
        }

        ClaudeCard(
            Modifier.searchableSetting(
                SettingsSection.OPENHANDS, L.settings.openHands.modelAndApiKey,
                keywords = "openhands model llm provider base url api key"
            )
        ) {
            Text("Model and API key", fontWeight = FontWeight.Bold, fontSize = 14.sp)
            Spacer(Modifier.height(6.dp))
            Text(
                "The model a turn runs on (\"anthropic/claude-sonnet-4-5\", \"openai/gpt-5\"…). Empty uses OpenHands' own default.",
                fontSize = 12.sp, color = MaterialTheme.colorScheme.onSurfaceVariant
            )
            Spacer(Modifier.height(10.dp))
            OutlinedTextField(
                value = model, onValueChange = { model = it },
                label = { Text("Model") }, singleLine = true, modifier = Modifier.fillMaxWidth()
            )
            Spacer(Modifier.height(8.dp))
            OutlinedTextField(
                value = baseUrl, onValueChange = { baseUrl = it },
                label = { Text("Base URL (optional)") }, singleLine = true, modifier = Modifier.fillMaxWidth()
            )
            Spacer(Modifier.height(8.dp))
            OutlinedTextField(
                value = apiKey, onValueChange = { apiKey = it },
                label = { Text(if (status?.hasKey == true) "API key (saved: type to replace)" else "API key") },
                singleLine = true, modifier = Modifier.fillMaxWidth(),
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password),
                visualTransformation = if (showKey) VisualTransformation.None else PasswordVisualTransformation(),
                trailingIcon = {
                    IconButton(onClick = { showKey = !showKey }) {
                        Icon(
                            if (showKey) Icons.Outlined.VisibilityOff else Icons.Outlined.Visibility,
                            contentDescription = null
                        )
                    }
                }
            )
            Spacer(Modifier.height(10.dp))
            Row(verticalAlignment = Alignment.CenterVertically) {
                Button(
                    onClick = {
                        scope.launch {
                            backend.saveConfig(
                                model = model.trim(),
                                baseUrl = baseUrl.trim(),
                                apiKey = apiKey.takeIf { it.isNotEmpty() }
                            ).onSuccess {
                                apiKey = ""
                                saved = "Saved"
                            }.onFailure { saved = it.message ?: "Could not save" }
                        }
                    },
                    enabled = state != OpenHandsState.OFFLINE && state != OpenHandsState.REFUSED
                ) { Text("Save") }
                saved?.let {
                    Spacer(Modifier.size(10.dp))
                    Text(it, fontSize = 12.sp, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
        }

        Spacer(Modifier.height(24.dp))
    }
}

@Composable
private fun StateCard(state: OpenHandsState, status: OpenHandsStatus?, installing: Boolean, onRefresh: () -> Unit) {
    ClaudeCard(Modifier.searchableSetting(SettingsSection.OPENHANDS, L.settings.openHands.status, keywords = "openhands status version python")) {
        Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
            Column(Modifier.weight(1f)) {
                Text("OpenHands", fontWeight = FontWeight.Bold, fontSize = 14.sp)
                Spacer(Modifier.height(4.dp))
                Text(state.label, fontSize = 13.sp)
                if (status != null && status.installed) {
                    Spacer(Modifier.height(4.dp))
                    Text(
                        "Version ${status.version.ifBlank { "?" }} · ${status.tool.ifBlank { "python" }}",
                        fontSize = 12.sp, color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                }
            }
            if (installing) {
                CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp)
            } else {
                IconButton(onClick = onRefresh) { Icon(Icons.Outlined.Refresh, contentDescription = "Refresh") }
            }
        }
        if (state == OpenHandsState.OFFLINE || state == OpenHandsState.REFUSED) {
            Spacer(Modifier.height(6.dp))
            Text(
                "The server must be running and must support OpenHands (update the server if this app is newer).",
                fontSize = 12.sp, color = MaterialTheme.colorScheme.error
            )
        }
    }
}

@Composable
private fun InstallLog(job: OpenHandsJob?) {
    if (job == null || job.lines.isEmpty()) return
    Spacer(Modifier.height(10.dp))
    Column(Modifier.fillMaxWidth().height(160.dp).verticalScroll(rememberScrollState())) {
        job.lines.takeLast(120).forEach { Text(it, fontSize = 10.sp, fontFamily = FontFamily.Monospace) }
    }
    if (!job.running && job.error.isNotBlank()) {
        Spacer(Modifier.height(6.dp))
        Text(job.error, fontSize = 12.sp, color = MaterialTheme.colorScheme.error)
    }
}

/** Opens Settings → OpenHands (from a chat's setup card or a failed turn). */
fun openOpenHandsSettings() {
    ai.antigem.ui.chat.ChatViewModelHolder.peek()?.requestSettingsSection(SettingsSection.OPENHANDS.name)
}
