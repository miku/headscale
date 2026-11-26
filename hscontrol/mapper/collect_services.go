package mapper

// WithCollectServices sets [tailcfg.MapResponse.CollectServices] from
// [types.Config.CollectServices]. A client keeps the value for the rest of
// the map stream and starts every stream with it off, so full maps carry it,
// like [MapResponseBuilder.WithDebugConfig]. While it is on, the client polls
// its listening ports and reports them in [tailcfg.Hostinfo.Services]; while
// it is off, the client reports only its PeerAPI entries.
func (b *MapResponseBuilder) WithCollectServices() *MapResponseBuilder {
	b.resp.CollectServices.Set(b.mapper.cfg.CollectServices)

	return b
}
