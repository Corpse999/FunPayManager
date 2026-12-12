// Package bundled — плагины, поставляемые вместе с приложением (копируются в каталог плагинов при первом запуске).
package bundled

import "embed"

// FS — корень совпадает с содержимым каталога plugins/: папки плагинов лежат прямо в корне
// (это формат, который ожидает core.Config.SeedPlugins).
//
//go:embed autoresponder
var FS embed.FS
