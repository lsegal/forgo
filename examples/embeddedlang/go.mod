module example.com/embeddedlang

go 1.25.0

require (
	example.com/route v0.0.0
	example.com/sql v0.0.0
)

replace (
	example.com/route => ./route
	example.com/sql => ./sql
)
