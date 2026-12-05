package subconfig

type Logger struct {
	// AlterToken 为 Server酱 SendKey，支持 Server酱 Max (scx-...)、Server酱³ (sctp...) 与 Server酱 Turbo (SCT...)
	AlterToken string `mapstructure:"alter_token" toml:"alter_token"`
	Level      string `mapstructure:"level"       toml:"level"`
}

var DefaultLogger = Logger{
	AlterToken: "",
	Level:      "info",
}
