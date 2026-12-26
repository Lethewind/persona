package persona.core.domain.tasks

import org.junit.Assert.assertEquals
import org.junit.Test

class StartFailurePermissionTest {
    @Test fun theHubsFixedPermissionRefusalIsAKnownCause() {
        assertEquals(
            StartFailurePlain.Known(StartCause.PermissionChanged),
            startFailurePlain("The execution permission or workspace has changed. Review the task before confirming again."),
        )
        assertEquals(StartFailurePlain.Known(StartCause.NotAllowed), startFailurePlain("open: permission denied"))
    }
}
