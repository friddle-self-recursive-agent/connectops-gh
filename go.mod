module github.com/friddle-self-recursive-agent/connectops-gh

go 1.26.0

require (
	github.com/friddle-self-recursive-agent/core_system_workservice v0.0.0
	gopkg.in/yaml.v3 v3.0.1
)

replace github.com/friddle-self-recursive-agent/core_system_workservice => ../core_system_workservice
