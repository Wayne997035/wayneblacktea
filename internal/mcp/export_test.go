package mcp

// waitBackground blocks until every background audit write tracked in
// bgWrites has finished. [F1127-08] newTestMCPServer calls it before closing
// the store. [F1127-80] It lives in a _test.go file so production code cannot
// call it: a handler waiting here would make its response wait on other
// requests' audit writes, or race a bgWrites.Go against Wait.
func (s *Server) waitBackground() { s.bgWrites.Wait() }
