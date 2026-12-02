package application

// A new handset runtime owns fresh services after a load, reset or restore.
func (m *Machine) attachNetworkProviders() {
	if s := m.guestServicesLocked(); s != nil {
		s.RankingExchange = m.rankingExchange
		s.HTTPRoutes = m.httpRoutes
	}
	if m.raptor != nil && m.raptor.Java != nil && m.raptor.Java.Host != nil {
		m.raptor.Java.Host.Services.RankingExchange = m.rankingExchange
		m.raptor.Java.Host.Services.HTTPRoutes = m.httpRoutes
	}
}
