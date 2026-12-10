package gofast

// FrameworkVersion é a versão pública da biblioteca GoFastAPI.
//
// É a fonte única de verdade usada pelo App (OpenAPI e tracing) e pelo comando
// `version` da CLI. O workflow de release verifica que a tag git (vX.Y.Z)
// corresponde a este valor antes de publicar artefatos.
//
// Em builds customizados o valor pode ser sobrescrito via linker:
//
//	go build -ldflags "-X github.com/Romario-Francisco-Soares/GoFastApi.FrameworkVersion=1.2.3"
var FrameworkVersion = "0.3.0"
