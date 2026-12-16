package mappers

import (
	"log"
	"reflect"
	"strings"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"layeh.com/radius"
)

type am struct{}
type RadiusMapper func(*radius.Packet, *config.OAuthUserInfo) (bool, error)

var mappers map[string]RadiusMapper

func init() {
	mappers = make(map[string]RadiusMapper)

	for method, mapper := range reflect.ValueOf(am{}).Methods() {
		if !method.IsExported() {
			log.Fatalf("Non-exported member %s in mappers struct. Not allowed!", method.Name)
			continue
		}
		// For some reason, this cast cannot use the type alias
		mapperTyped, ok := mapper.Interface().(func(*radius.Packet, *config.OAuthUserInfo) (bool, error))
		if !ok {
			log.Printf("Mapper %s did not conform to RadiusMapper interface %v %v", method.Name, mapper.Type(), reflect.TypeOf(mapper.Interface()))
			continue
		}
		name := strings.ToLower(method.Name)
		log.Printf("Added RADIUS mapper %s", name)
		mappers[name] = mapperTyped
	}
}

func GetByName(name string) RadiusMapper {
	if name == "" {
		return nil
	}

	mapper, ok := mappers[strings.ToLower(strings.Trim(name, " "))]
	if !ok {
		log.Fatalf("Unknown mapper: %s", name)
		return nil
	}
	return mapper
}
