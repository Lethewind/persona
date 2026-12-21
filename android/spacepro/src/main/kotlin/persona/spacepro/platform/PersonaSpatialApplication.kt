package persona.spacepro.platform

import android.app.Application
import com.pico.spatial.ui.foundation.dsl.launch
import persona.spacepro.personaSpatialApp
import persona.spacepro.state.SpatialAppController

class PersonaSpatialApplication : Application() {
    private var connectivityMonitor: SpatialSystemConnectivityMonitor? = null

    override fun onCreate() {
        super.onCreate()
        SpatialAppController.shared.bootstrap(applicationContext)
        connectivityMonitor = SpatialSystemConnectivityMonitor(
            application = this,
            onForegroundChanged = SpatialAppController.shared::onAppForegroundChanged,
            onNetworkChanged = SpatialAppController.shared::refreshSystemNetwork,
            onCallbackRegistrationChanged = SpatialAppController.shared::setSystemNetworkCallbackRegistered,
        ).also(SpatialSystemConnectivityMonitor::start)
        launch(::personaSpatialApp)
    }

    override fun onTerminate() {
        connectivityMonitor?.stop()
        connectivityMonitor = null
        super.onTerminate()
    }
}
