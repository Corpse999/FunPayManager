// Package bundled — плагины, поставляемые вместе с нодой. Каждый копируется в каталог плагинов один раз.
package bundled

import "embed"

// FS — корень совпадает с содержимым каталога plugins/: папки плагинов лежат прямо в корне
// (это формат, который ожидает core.Config.SeedPlugins).
//
//go:embed autoresponder telegram-notify
var FS embed.FS
