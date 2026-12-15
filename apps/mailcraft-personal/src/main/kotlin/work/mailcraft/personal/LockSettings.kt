// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp

@Composable
internal fun LockSettings(
    enabled:Boolean, canScan:Boolean, busy:Boolean, change:(Boolean)->Unit,
    dismiss:()->Unit, lockNow:()->Unit, signOut:()->Unit,
) {
    AlertDialog(
        onDismissRequest={if(!busy)dismiss()},
        title={Text("App lock")},
        text={
            Column(Modifier.verticalScroll(rememberScrollState())) {
                Row(Modifier.fillMaxWidth().heightIn(min=56.dp)
                    .toggleable(enabled,enabled=!busy,role=Role.Switch,onValueChange=change),
                    verticalAlignment=Alignment.CenterVertically) {
                    Text("Lock on exit",Modifier.weight(1f),style=MaterialTheme.typography.titleMedium)
                    Switch(checked=enabled,onCheckedChange=null,enabled=!busy)
                }
                Text(when {
                    !enabled -> "Anyone using your unlocked phone can open MailCraft++. Turn this on to lock mail when you leave."
                    canScan -> "Unlock with an enrolled fingerprint or face, or sign in with your password."
                    else -> "Sign in again when you return. To use biometrics, enroll a supported fingerprint or face in Android settings and sign in again."
                },style=MaterialTheme.typography.bodyMedium)
                if(busy)LinearProgressIndicator(Modifier.fillMaxWidth().padding(top=12.dp))
                if(enabled)OutlinedButton(onClick=lockNow, enabled=!busy,
                    modifier=Modifier.fillMaxWidth().padding(top=16.dp)) { Text("Lock now") }
                HorizontalDivider(Modifier.padding(vertical=12.dp))
                Text("Signing out also stops mail alerts on this phone.",style=MaterialTheme.typography.bodySmall)
            }
        },
        dismissButton={TextButton(onClick=signOut,enabled=!busy){Text("Sign out",color=MaterialTheme.colorScheme.error)}},
        confirmButton={TextButton(onClick=dismiss,enabled=!busy){Text("Done")}},
    )
}
