package config

import "github.com/kelseyhightower/envconfig"

type Config struct {
	HTTPAddr string `envconfig:"TINVEST_HTTP_ADDR" required:"true" default:":8080"`

	Token string `envconfig:"TINVEST_TOKEN" required:"true" default:""`

	// FinamToken — секрет Finam Trade API (личный кабинет → «Токены»). Пустой —
	// счета Финама (недвижимость) не подтягиваются.
	FinamToken string `envconfig:"FINAM_TOKEN"`

	// Savings — остаток накопительного счёта в рублях (напр. "500000"), задаётся
	// вручную: API для него у Т-Банка нет. Идёт в «Кеш». Пустой — не учитывается.
	Savings string `envconfig:"TINVEST_SAVINGS"`

	RegistryFile     string `envconfig:"TINVEST_REGISTRY_FILE"`
	RegistrySchedule string `envconfig:"TINVEST_REGISTRY_SCHEDULE"`

	PortfolioFile     string `envconfig:"TINVEST_PORTFOLIO_FILE"`
	PortfolioSchedule string `envconfig:"TINVEST_PORTFOLIO_SCHEDULE"`
}

func LoadConfig() (Config, error) {
	var cfg Config
	err := envconfig.Process("", &cfg)
	return cfg, err
}
