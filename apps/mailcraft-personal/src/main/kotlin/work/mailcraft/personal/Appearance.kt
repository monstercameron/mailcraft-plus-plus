// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.content.Context
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.Composable
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp

internal enum class Appearance(val key: String, val label: String) {
    System("system", "System default"),
    Light("light", "Light"),
    Dark("dark", "Dark");

    @Composable
    fun isDark(): Boolean = when (this) {
        System -> isSystemInDarkTheme()
        Light -> false
        Dark -> true
    }

    @Composable
    fun description(): String = if (this == System) {
        "Appearance, System default, " + if (isDark()) "Dark" else "Light"
    } else "Appearance, $label"

    fun save(context: Context) {
        preferences(context).edit().putString("mode", key).apply()
    }

    companion object {
        private fun preferences(context: Context) =
            context.getSharedPreferences("appearance", Context.MODE_PRIVATE)

        fun load(context: Context): Appearance {
            val saved = preferences(context).getString("mode", null)
            return entries.firstOrNull { it.key == saved } ?: System
        }
    }
}

internal val LocalAppearance = staticCompositionLocalOf { Appearance.System }

@Composable
internal fun AppearancePicker(onSelect: (Appearance) -> Unit, dismiss: () -> Unit) {
    val current = LocalAppearance.current
    val device = if (isSystemInDarkTheme()) "Dark" else "Light"
    AlertDialog(
        onDismissRequest = dismiss,
        title = { Text("Appearance") },
        text = {
            Column(Modifier.selectableGroup().verticalScroll(rememberScrollState())) {
                Appearance.entries.forEach { option ->
                    val selected = current == option
                    Row(
                        Modifier.fillMaxWidth().heightIn(min = 52.dp)
                            .selectable(selected, role = Role.RadioButton, onClick = { onSelect(option) })
                            .padding(vertical = 8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        RadioButton(selected = selected, onClick = null)
                        Spacer(Modifier.width(16.dp))
                        Column {
                            Text(option.label, style = MaterialTheme.typography.bodyLarge)
                            if (option == Appearance.System) {
                                Text("Currently $device", style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant)
                            }
                        }
                    }
                }
            }
        },
        confirmButton = { TextButton(onClick = dismiss) { Text("Cancel") } },
    )
}
