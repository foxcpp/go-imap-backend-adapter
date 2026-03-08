package utils

type Server struct {
	T *testing.T

	Backend *Backend

	server   *imapserver.Server
	listener net.Listener
	connect  func() net.Conn
}

func (s *Server) RunTCP() (port int) {
	if s.listener != nil {
		panic("Server.Run cannot be called twice")
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.T.Fatal(err)
	}
	port = l.Addr().(*net.TCPAddr).Port

	s.listener = l
	s.connect = func() net.Conn {
		conn, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			s.T.Fatal(err)
		}
		return conn
	}

	s.T.Log("test server listening on 127.0.0.1:" + strconv.Itoa(port))

	go func() {
		if err := s.server.Serve(s.listener); err != nil {
			s.T.Error("Serve failed:", err)
		}
	}()

	return port
}

func (s *Server) Close() {
	if err := s.server.Close(); err != nil {
		s.T.Fatal(err)
	}
}

func (s *Server) Account() (username, password string) {
	username = "acct" + strconv.Itoa(len(s.Auth.Creds))
	password = "password"

	s.Auth.Creds[username] = password

	acct, err := s.Accounts.Create(context.Background(), username)
	if err != nil {
		s.T.Fatal(err)
	}
	s.T.Log("account", acct.Name, "id", acct.ID)

	return username, password
}

func TestServer(t *testing.T) *Server {
	t.Log("db implementation:", *flagDBImpl)

	s := &Server{}
	s.T = t

	// TODO: Initialize Backend here and set to s.Backend

	s.server = imapserver.New(s.Backend.Options())

	return s
}
