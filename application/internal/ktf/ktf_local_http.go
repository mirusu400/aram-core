package ktf

import (
	"net/http"
	"strings"

	shared "github.com/mirusu400/aram-core/runtime"
)

func isMSFHTTPURL(rawURL string) bool {
	lower := strings.ToLower(rawURL)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// localHTTPMethod handles MSF response accessors and checks the request phase
// before the common Java socket getters/setters create objects or change them.
func (r *Runtime) localHTTPMethod(instance uint32, id shared.ServiceID, method string) (uint32, bool, error) {
	info, err := r.Services.Network.HTTPInfo(r.ServiceOwner, id)
	if err != nil {
		return 0, true, r.raiseHostJavaException("java/io/IOException")
	}
	switch method {
	case "getOutputStream()Ljava/io/OutputStream;", "setRequestMethod(Ljava/lang/String;)V",
		"setRequestProperty(Ljava/lang/String;Ljava/lang/String;)V":
		if info.State != shared.ConnectionNew {
			return 0, true, r.raiseHostJavaException("java/io/IOException")
		}
		return 0, false, nil
	case "getResponseCode()I", "getResponseMessage()Ljava/lang/String;",
		"getLength()J", "getType()Ljava/lang/String;", "getEncoding()Ljava/lang/String;",
		"getHeaderField(Ljava/lang/String;)Ljava/lang/String;", "getInputStream()Ljava/io/InputStream;":
	default:
		return 0, false, nil
	}
	if info.State == shared.ConnectionNew {
		verb := "GET"
		if address := r.lwcEventData[instance]; address != 0 {
			verb = r.javaStringValue(address)
		}
		properties := r.Vectors[instance]
		headers := make([]shared.HTTPProperty, 0, len(properties)/2)
		for i := 0; i+1 < len(properties); i += 2 {
			headers = append(headers, shared.HTTPProperty{Name: r.javaStringValue(properties[i]), Value: r.javaStringValue(properties[i+1])})
		}
		if err := r.Services.Network.BeginHTTPStream(r.ServiceOwner, id, verb, headers); err != nil {
			return 0, true, r.raiseHostJavaException("java/io/IOException")
		}
	}
	if info.State != shared.ConnectionConnected {
		handled, err := r.Services.CompleteLocalHTTP(r.ServiceOwner, id)
		if err != nil || !handled {
			return 0, true, r.raiseHostJavaException("java/io/IOException")
		}
		info, err = r.Services.Network.HTTPInfo(r.ServiceOwner, id)
		if err != nil {
			return 0, true, err
		}
	}
	var header string
	switch method {
	case "getResponseCode()I":
		return uint32(info.ResponseCode), true, nil
	case "getResponseMessage()Ljava/lang/String;":
		address, err := r.NewJavaString(http.StatusText(int(info.ResponseCode)))
		return address, true, err
	case "getLength()J":
		return r.javaLongResult(info.ResponseBytes), true, nil
	case "getType()Ljava/lang/String;":
		header = "Content-Type"
	case "getEncoding()Ljava/lang/String;":
		header = "Content-Encoding"
	case "getHeaderField(Ljava/lang/String;)Ljava/lang/String;":
		key, err := r.parameter(2)
		if err != nil {
			return 0, true, err
		}
		header = r.javaStringValue(key)
	default:
		// The common getter creates an input stream bound to this service.
		return 0, false, nil
	}
	if value, ok := r.Services.Network.HTTPResponseHeader(r.ServiceOwner, id, header); ok {
		address, err := r.NewJavaString(value)
		return address, true, err
	}
	return 0, true, nil
}
